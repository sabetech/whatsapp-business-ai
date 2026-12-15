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
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/phone"
	"opk-whatsapp-ai/internal/users"
	"opk-whatsapp-ai/internal/whatsapp"
)

const (
	maxWebhookBody       = 1 << 20
	maxWhatsAppMessage   = 4000
	whatsAppReplyTimeout = 3 * time.Minute
	maxConcurrentReplies = 4
)

// Replies sent to users.
const (
	msgNotRegistered = "Sorry, this WhatsApp number is not registered to use this service. Please contact your administrator."
	msgTextOnly      = "Sorry, I can only read text messages at the moment."
	msgTooLong       = "Sorry, that message is too long. Please keep questions under 4,000 characters."
	msgFailed        = "Sorry, I couldn't process your request right now. Please try again shortly."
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
// sender, user directory and agent.
type WhatsAppOrg struct {
	ID        string
	Messenger Messenger
	Users     UserFinder
	Agent     Responder
}

// WhatsAppHandler receives WhatsApp Cloud API webhooks for every
// organization's business number and replies to messages from each
// organization's registered users.
type WhatsAppHandler struct {
	// orgs maps a business number's phone number ID to its organization.
	// Messages sent to a number not listed here are ignored.
	orgs        map[string]WhatsAppOrg
	verifyToken string
	appSecret   []byte

	seen *seenSet
	sem  chan struct{}
	wg   sync.WaitGroup
}

// NewWhatsAppHandler creates the webhook handler. orgs maps each business
// number's phone number ID to its organization; the verify token and app
// secret belong to the single Meta app that receives all their webhooks.
func NewWhatsAppHandler(orgs map[string]WhatsAppOrg, verifyToken, appSecret string) *WhatsAppHandler {
	return &WhatsAppHandler{
		orgs:        orgs,
		verifyToken: verifyToken,
		appSecret:   []byte(appSecret),
		seen:        newSeenSet(time.Hour),
		sem:         make(chan struct{}, maxConcurrentReplies),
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

// Receive validates the webhook signature, acknowledges immediately, and
// processes each new message in the background.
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
		// The business number the message was sent to decides the
		// organization; the sender has no say in it.
		org, ok := h.orgs[in.PhoneNumberID]
		if !ok {
			log.Printf("whatsapp: ignoring message for unknown business number %s", in.PhoneNumberID)
			continue
		}

		msg := in.Message
		// Meta retries deliveries; process each message ID once.
		if msg.ID == "" || !h.seen.add(msg.ID) {
			continue
		}

		h.wg.Add(1)
		go func(org WhatsAppOrg, msg whatsapp.Message) {
			defer h.wg.Done()
			h.sem <- struct{}{}
			defer func() { <-h.sem }()
			h.handleMessage(org, msg)
		}(org, msg)
	}

	c.Status(http.StatusOK)
}

// Wait blocks until in-flight messages finish (used in tests and shutdown).
func (h *WhatsAppHandler) Wait() { h.wg.Wait() }

func (h *WhatsAppHandler) handleMessage(org WhatsAppOrg, msg whatsapp.Message) {
	ctx, cancel := context.WithTimeout(context.Background(), whatsAppReplyTimeout)
	defer cancel()

	from := msg.From
	masked := phone.Mask(from)

	reply := func(body string) {
		if err := org.Messenger.SendText(ctx, from, body); err != nil {
			log.Printf("whatsapp[%s]: send to %s failed: %v", org.ID, masked, err)
		}
	}

	user, err := org.Users.FindByPhone(ctx, from)
	switch {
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

	log.Printf("whatsapp[%s]: message %s from user %s (%s)", org.ID, msg.ID, user.ID, user.Role)

	answer, err := org.Agent.RunForCaller(ctx, text, agent.Caller{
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

// seenSet remembers message IDs for a while to drop duplicate deliveries.
type seenSet struct {
	mu  sync.Mutex
	ttl time.Duration
	ids map[string]time.Time
}

func newSeenSet(ttl time.Duration) *seenSet {
	return &seenSet{ttl: ttl, ids: map[string]time.Time{}}
}

// add records id and reports whether it was new.
func (s *seenSet) add(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if t, ok := s.ids[id]; ok && now.Sub(t) < s.ttl {
		return false
	}

	if len(s.ids) > 1000 {
		for k, t := range s.ids {
			if now.Sub(t) >= s.ttl {
				delete(s.ids, k)
			}
		}
	}

	s.ids[id] = now
	return true
}
