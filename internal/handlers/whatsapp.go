package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/billing"
	"opk-whatsapp-ai/internal/conversation"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/monitor"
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
	msgReset         = "Okay, let's start fresh. What would you like to know?"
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
	// Billing charges parents a subscription; nil: free for everyone.
	Billing Gatekeeper
}

// Gatekeeper decides whether a user may ask a question (e.g. whether a
// parent's subscription is active) and counts answered questions.
type Gatekeeper interface {
	Gate(ctx context.Context, number string, u *users.User) (billing.Decision, error)
	Answered(ctx context.Context, number string, u *users.User)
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
	// conversations remembers recent exchanges per person; nil forgets
	// every message.
	conversations *conversation.Store
	// monitor records each message's outcome; nil records nothing.
	monitor *monitor.Monitor
}

// SetMonitor records every message's outcome in m.
func (h *WhatsAppHandler) SetMonitor(m *monitor.Monitor) { h.monitor = m }

// NewWhatsAppHandler creates the webhook handler. orgs maps each business
// number's phone number ID to its organization; the verify token and app
// secret belong to the single Meta app that receives all their webhooks.
//
// conversations keeps each person's recent exchanges so follow-up
// questions make sense; nil answers every message on its own.
func NewWhatsAppHandler(orgs map[string]WhatsAppOrg, q Enqueuer, verifyToken, appSecret string, conversations *conversation.Store) *WhatsAppHandler {
	return &WhatsAppHandler{
		orgs:          orgs,
		queue:         q,
		verifyToken:   verifyToken,
		appSecret:     []byte(appSecret),
		conversations: conversations,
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
		h.monitor.Record(monitor.Event{Channel: "whatsapp", Outcome: monitor.WebhookRefused,
			Error: "invalid signature: check WHATSAPP_APP_SECRET matches the Meta app"})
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
			h.monitor.Record(monitor.Event{Channel: "whatsapp", Outcome: monitor.UnknownNumber,
				Error: "message for business number " + in.PhoneNumberID + ", which no organization has in orgs.json"})
			continue
		}
		if in.Message.ID == "" {
			continue
		}

		job := queue.Job{PhoneNumberID: in.PhoneNumberID, Message: in.Message}
		if err := h.queue.Enqueue(c.Request.Context(), job); err != nil {
			log.Printf("whatsapp: enqueue message %s failed: %v", in.Message.ID, err)
			h.monitor.Record(monitor.Event{Org: h.orgs[in.PhoneNumberID].ID, Channel: "whatsapp",
				Outcome: monitor.EnqueueFailed, User: phone.Mask(in.Message.From), Error: err.Error()})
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
	ctx, usage := llm.WithUsage(ctx)

	msg := job.Message
	from := msg.From
	masked := phone.Mask(from)

	// What happened, recorded for the dashboard when Process returns.
	ev := monitor.Event{Time: time.Now(), Org: org.ID, Channel: "whatsapp", User: masked}
	set := func(outcome string, err error) {
		ev.Outcome = outcome
		if err != nil {
			ev.Error = err.Error()
		}
	}
	defer func() {
		if ev.Outcome == "" {
			return // nothing to record (e.g. an empty message)
		}
		u := usage.Snapshot()
		ev.Duration = time.Since(ev.Time)
		ev.LLMCalls, ev.LLMFailed = u.Calls, u.FailedCalls
		ev.PromptTokens, ev.CompletionTokens, ev.Cost = u.PromptTokens, u.CompletionTokens, u.Cost
		h.monitor.Record(ev)
	}()

	reply := func(body string) {
		if err := org.Messenger.SendText(ctx, from, body); err != nil {
			log.Printf("whatsapp[%s]: send to %s failed: %v", org.ID, masked, err)
			if ev.Outcome != "" && monitor.Level(ev.Outcome) != monitor.LevelFailed {
				ev.Error = "after " + ev.Outcome + ": " + err.Error()
			} else if ev.Error != "" {
				err = fmt.Errorf("%s; then the reply failed: %w", ev.Error, err)
				ev.Error = err.Error()
			} else {
				ev.Error = err.Error()
			}
			ev.Outcome = monitor.SendFailed
		}
	}

	user, err := org.Users.FindByPhone(ctx, from)
	switch {
	case errors.Is(err, datasource.ErrUnavailable):
		// Answer at once: this organization's data source is down, and
		// waiting on it would hold a worker other organizations need.
		log.Printf("whatsapp[%s]: data source unavailable; told %s to try later", org.ID, masked)
		set(monitor.Unavailable, err)
		reply(msgUnavailable)
		return
	case errors.Is(err, users.ErrAmbiguous):
		log.Printf("whatsapp[%s]: %s matches several users; denying", org.ID, masked)
		set(monitor.NotRegistered, err)
		reply(msgNotRegistered)
		return
	case err != nil:
		log.Printf("whatsapp[%s]: user lookup for %s failed: %v", org.ID, masked, err)
		set(monitor.LookupFailed, err)
		reply(msgFailed)
		return
	case user == nil:
		log.Printf("whatsapp[%s]: unregistered sender %s", org.ID, masked)
		set(monitor.NotRegistered, nil)
		reply(msgNotRegistered)
		return
	}
	ev.Role = user.Role

	if err := org.Messenger.MarkRead(ctx, msg.ID); err != nil {
		log.Printf("whatsapp[%s]: mark read failed: %v", org.ID, err)
	}

	if msg.Type != "text" || msg.Text == nil {
		set(monitor.TextOnly, nil)
		reply(msgTextOnly)
		return
	}

	text := strings.TrimSpace(msg.Text.Body)
	if text == "" {
		return
	}
	if len(text) > maxWhatsAppMessage {
		set(monitor.TooLong, nil)
		reply(msgTooLong)
		return
	}

	// One conversation per person and identity in this organization: the
	// key never lets one person's history reach another, or follow a
	// number whose user changes (e.g. from staff to parent).
	key := strings.Join([]string{"whatsapp", org.ID, from, user.Kind, user.ID, user.Role}, "\x00")
	conv, err := h.conversations.Begin(ctx, key)
	if err != nil {
		// Earlier messages from the same person took the whole reply time.
		log.Printf("whatsapp[%s]: gave up waiting for %s's earlier messages: %v", org.ID, masked, err)
		set(monitor.Busy, err)
		reply(msgFailed)
		return
	}
	defer conv.End()

	if conversation.IsReset(text) {
		conv.Reset()
		set(monitor.Reset, nil)
		reply(msgReset)
		return
	}

	note := ""
	if org.Billing != nil {
		decision, err := org.Billing.Gate(ctx, from, user)
		if err != nil {
			log.Printf("whatsapp[%s]: subscription check for %s failed: %v", org.ID, masked, err)
			set(monitor.BillingFailed, err)
			reply(msgFailed)
			return
		}
		if !decision.Allowed {
			log.Printf("whatsapp[%s]: %s (%s) has no active subscription; sent payment options", org.ID, user.ID, user.Role)
			switch decision.Reason {
			case billing.ReasonLimit:
				set(monitor.Limit, nil)
			case billing.ReasonNoLink:
				set(monitor.LinkFailed, errors.New("no payment link could be created; see the log"))
			default:
				set(monitor.Paywall, nil)
			}
			reply(decision.Reply)
			return
		}
		note = decision.Note
	}

	responder, err := org.AgentFor(user)
	switch {
	case errors.Is(err, datasource.ErrUnavailable):
		log.Printf("whatsapp[%s]: data source unavailable; told %s to try later", org.ID, masked)
		set(monitor.Unavailable, err)
		reply(msgUnavailable)
		return
	case errors.Is(err, users.ErrNotPermitted):
		log.Printf("whatsapp[%s]: user %s (%s) is not permitted", org.ID, user.ID, user.Role)
		set(monitor.NotPermitted, nil)
		reply(msgNotRegistered)
		return
	case err != nil:
		log.Printf("whatsapp[%s]: choose agent for %s: %v", org.ID, user.ID, err)
		set(monitor.AgentFailed, err)
		reply(msgFailed)
		return
	}

	log.Printf("whatsapp[%s]: message %s from user %s (%s)", org.ID, msg.ID, user.ID, user.Role)

	answer, err := responder.RunForCaller(ctx, text, agent.Caller{
		Name:    user.Name,
		Role:    user.Role,
		Channel: "whatsapp",
		History: conv.History(),
	})
	if errors.Is(err, datasource.ErrUnavailable) {
		log.Printf("whatsapp[%s]: data source unavailable during message %s", org.ID, msg.ID)
		set(monitor.Unavailable, err)
		reply(msgUnavailable)
		return
	}
	if err != nil {
		log.Printf("whatsapp[%s]: agent failed for message %s: %v", org.ID, msg.ID, err)
		set(monitor.AgentFailed, err)
		reply(msgFailed)
		return
	}

	conv.Add(text, answer)
	if org.Billing != nil {
		org.Billing.Answered(ctx, from, user)
	}
	if note != "" {
		answer += "\n\n" + note
	}
	set(monitor.Answered, nil)
	reply(answer)
}
