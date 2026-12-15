package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/phone"
	"opk-whatsapp-ai/internal/queue"
	"opk-whatsapp-ai/internal/users"
	"opk-whatsapp-ai/internal/whatsapp"
)

const (
	maxWebhookBody     = 1 << 20
	maxWhatsAppMessage = 4000
	// WhatsAppReplyTimeout bounds answering one message. The queue lease
	// (and SQS visibility timeout) must be longer.
	WhatsAppReplyTimeout = 3 * time.Minute
)

// Replies sent to users.
const (
	msgNotRegistered = "Sorry, this WhatsApp number is not registered to use this service. Please contact your administrator."
	msgTextOnly      = "Sorry, I can only read text messages at the moment."
	msgTooLong       = "Sorry, that message is too long. Please keep questions under 4,000 characters."
	msgFailed        = "Sorry, I couldn't process your request right now. Please try again shortly."
	msgUnavailable   = "Sorry, I can't reach the records right now. Please try again in a little while."
)

// Messenger sends WhatsApp messages.
type Messenger interface {
	SendText(ctx context.Context, to, body string) error
	MarkRead(ctx context.Context, messageID string) error
}

// UserFinder resolves a phone number to a registered user.
type UserFinder interface {
	FindByPhone(ctx context.Context, number string) (*users.User, error)
}

// Responder answers a question on behalf of a caller.
type Responder interface {
	RunForCaller(ctx context.Context, message string, caller agent.Caller) (string, error)
}

// WhatsAppOrg is what the handler needs from one organization: its own
// sender, user directory, and the agent that answers each user.
type WhatsAppOrg struct {
	ID        string
	Messenger Messenger
	Users     UserFinder
	// AgentFor returns the agent for a registered user (for a school
	// parent, one limited to their children). users.ErrNotPermitted
	// refuses the user.
	AgentFor func(u *users.User) (Responder, error)
}

// Enqueuer stores incoming messages until a worker answers them.
type Enqueuer interface {
	Enqueue(ctx context.Context, job queue.Job) error
}

// WhatsAppHandler receives WhatsApp Cloud API webhooks for every
// organization's business number. The webhook only verifies and enqueues
// messages; workers call Process to answer them (see queue.Consume).
type WhatsAppHandler struct {
	// orgs maps a business number's phone number ID to its organization.
	// Messages sent to a number not listed here are ignored.
	orgs        map[string]WhatsAppOrg
	queue       Enqueuer
	verifyToken string
	appSecret   []byte
}

// NewWhatsAppHandler creates the webhook handler. orgs maps each business
// number's phone number ID to its organization; the verify token and app
// secret belong to the single Meta app that receives all their webhooks.
func NewWhatsAppHandler(orgs map[string]WhatsAppOrg, q Enqueuer, verifyToken, appSecret string) *WhatsAppHandler {
	return &WhatsAppHandler{
		orgs:        orgs,
		queue:       q,
		verifyToken: verifyToken,
		appSecret:   []byte(appSecret),
	}
}

func (h *WhatsAppHandler) RegisterRoutes(router *gin.Engine) {
	router.GET("/webhook/whatsapp", h.Verify)
	router.POST("/webhook/whatsapp", h.Receive)
}

// Verify answers Meta's one-time webhook verification challenge.
func (h *WhatsAppHandler) Verify(c *gin.Context) {
	mode := c.Query("hub.mode")
	token := c.Query("hub.verify_token")

	if mode != "subscribe" || subtle.ConstantTimeCompare([]byte(token), []byte(h.verifyToken)) != 1 {
		c.Status(http.StatusForbidden)
		return
	}

	c.String(http.StatusOK, c.Query("hub.challenge"))
}

// Receive validates the webhook signature, enqueues each message sent to a
// known business number, and answers 200. If a message cannot be enqueued
// it answers 503 so Meta delivers the webhook again (duplicates are dropped
// by the workers).
func (h *WhatsAppHandler) Receive(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxWebhookBody))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	if !whatsapp.ValidSignature(body, c.GetHeader("X-Hub-Signature-256"), h.appSecret) {
		log.Printf("whatsapp: rejected webhook with invalid signature")
		c.Status(http.StatusUnauthorized)
		return
	}

	var payload whatsapp.WebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	for _, in := range payload.IncomingMessages() {
		if _, ok := h.orgs[in.PhoneNumberID]; !ok {
			log.Printf("whatsapp: ignoring message for unknown business number %s", in.PhoneNumberID)
			continue
		}
		if in.Message.ID == "" {
			continue
		}

		job := queue.Job{PhoneNumberID: in.PhoneNumberID, Message: in.Message}
		if err := h.queue.Enqueue(c.Request.Context(), job); err != nil {
			log.Printf("whatsapp: enqueue message %s failed: %v", in.Message.ID, err)
			c.Status(http.StatusServiceUnavailable)
			return
		}
	}

	c.Status(http.StatusOK)
}

// Process answers one queued message. The business number the message was
// sent to decides the organization; the sender has no say in it.
func (h *WhatsAppHandler) Process(ctx context.Context, job queue.Job) {
	org, ok := h.orgs[job.PhoneNumberID]
	if !ok {
		// The number was removed from the configuration after the message
		// was queued.
		log.Printf("whatsapp: dropping queued message %s for unknown business number %s", job.Message.ID, job.PhoneNumberID)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, WhatsAppReplyTimeout)
	defer cancel()

	msg := job.Message

	from := msg.From
	masked := phone.Mask(from)

	reply := func(body string) {
		if err := org.Messenger.SendText(ctx, from, body); err != nil {
			log.Printf("whatsapp[%s]: send to %s failed: %v", org.ID, masked, err)
		}
	}

	user, err := org.Users.FindByPhone(ctx, from)
	switch {
	case errors.Is(err, datasource.ErrUnavailable):
		// Answer at once: this organization's data source is down, and
		// waiting on it would hold a worker other organizations need.
		log.Printf("whatsapp[%s]: data source unavailable; told %s to try later", org.ID, masked)
		reply(msgUnavailable)
		return
	case errors.Is(err, users.ErrAmbiguous):
		log.Printf("whatsapp[%s]: %s matches several users; denying", org.ID, masked)
		reply(msgNotRegistered)
		return
	case err != nil:
		log.Printf("whatsapp[%s]: user lookup for %s failed: %v", org.ID, masked, err)
		reply(msgFailed)
		return
	case user == nil:
		log.Printf("whatsapp[%s]: unregistered sender %s", org.ID, masked)
		reply(msgNotRegistered)
		return
	}

	if err := org.Messenger.MarkRead(ctx, msg.ID); err != nil {
		log.Printf("whatsapp[%s]: mark read failed: %v", org.ID, err)
	}

	if msg.Type != "text" || msg.Text == nil {
		reply(msgTextOnly)
		return
	}

	text := strings.TrimSpace(msg.Text.Body)
	if text == "" {
		return
	}
	if len(text) > maxWhatsAppMessage {
		reply(msgTooLong)
		return
	}

	responder, err := org.AgentFor(user)
	switch {
	case errors.Is(err, datasource.ErrUnavailable):
		log.Printf("whatsapp[%s]: data source unavailable; told %s to try later", org.ID, masked)
		reply(msgUnavailable)
		return
	case errors.Is(err, users.ErrNotPermitted):
		log.Printf("whatsapp[%s]: user %s (%s) is not permitted", org.ID, user.ID, user.Role)
		reply(msgNotRegistered)
		return
	case err != nil:
		log.Printf("whatsapp[%s]: choose agent for %s: %v", org.ID, user.ID, err)
		reply(msgFailed)
		return
	}

	log.Printf("whatsapp[%s]: message %s from user %s (%s)", org.ID, msg.ID, user.ID, user.Role)

	answer, err := responder.RunForCaller(ctx, text, agent.Caller{
		Name:    user.Name,
		Role:    user.Role,
		Channel: "whatsapp",
	})
	if err != nil {
		log.Printf("whatsapp[%s]: agent failed for message %s: %v", org.ID, msg.ID, err)
		reply(msgFailed)
		return
	}

	reply(answer)
}
