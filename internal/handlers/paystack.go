package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/billing"
	"opk-whatsapp-ai/internal/monitor"
	"opk-whatsapp-ai/internal/paystack"
	"opk-whatsapp-ai/internal/phone"
)

// PaymentConfirmer completes a payment Paystack reported (billing.Service).
type PaymentConfirmer interface {
	Confirm(ctx context.Context, reference string) (number, message string, err error)
}

// PaystackOrg is an organization that takes payments: the secret key its
// webhooks are signed with, where to complete payments, and how to thank
// the payer.
type PaystackOrg struct {
	ID        string
	Secret    string
	Payments  PaymentConfirmer
	Messenger Messenger
}

// PaystackHandler receives Paystack webhooks for every organization that
// takes payments.
type PaystackHandler struct {
	orgs    []PaystackOrg
	monitor *monitor.Monitor
}

// SetMonitor records payments and payment failures in m.
func (h *PaystackHandler) SetMonitor(m *monitor.Monitor) { h.monitor = m }

func NewPaystackHandler(orgs []PaystackOrg) *PaystackHandler {
	return &PaystackHandler{orgs: orgs}
}

func (h *PaystackHandler) RegisterRoutes(router *gin.Engine) {
	router.POST("/webhook/paystack", h.Receive)
}

// Receive completes a successful payment and thanks the parent on
// WhatsApp. It answers 200 for anything it need not act on (other events,
// payments that are not ours) and 500 when Paystack should send it again.
func (h *PaystackHandler) Receive(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxWebhookBody))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	sig := c.GetHeader("X-Paystack-Signature")
	var signed []PaystackOrg
	for _, o := range h.orgs {
		if paystack.ValidSignature(body, sig, o.Secret) {
			signed = append(signed, o)
		}
	}
	if len(signed) == 0 {
		log.Printf("paystack: rejected webhook with invalid signature")
		h.monitor.Record(monitor.Event{Channel: "paystack", Outcome: monitor.WebhookRefused,
			Error: "invalid signature: check the Paystack secret key in .env"})
		c.Status(http.StatusUnauthorized)
		return
	}

	var ev paystack.Event
	if err := json.Unmarshal(body, &ev); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if ev.Event != "charge.success" || ev.Data.Reference == "" {
		c.Status(http.StatusOK)
		return
	}

	// Organizations may share one Paystack account; the payment's record
	// says whose it is. Payments made elsewhere on the account are ignored.
	for _, o := range signed {
		number, message, err := o.Payments.Confirm(c.Request.Context(), ev.Data.Reference)
		if errors.Is(err, billing.ErrUnknownPayment) {
			continue
		}
		if err != nil {
			log.Printf("paystack[%s]: confirm payment %s: %v", o.ID, ev.Data.Reference, err)
			h.monitor.Record(monitor.Event{Org: o.ID, Channel: "paystack", Outcome: monitor.PaymentFailed,
				Error: "payment " + ev.Data.Reference + ": " + err.Error()})
			c.Status(http.StatusInternalServerError)
			return
		}
		if number != "" {
			pe := monitor.Event{Org: o.ID, Channel: "paystack", Outcome: monitor.PaymentReceived,
				Role: "parent", User: phone.Mask(number)}
			if o.Messenger != nil {
				if err := o.Messenger.SendText(c.Request.Context(), number, message); err != nil {
					log.Printf("paystack[%s]: thank %s on WhatsApp: %v", o.ID, phone.Mask(number), err)
					pe.Error = "payment applied, but the WhatsApp thank-you failed: " + err.Error()
				}
			}
			h.monitor.Record(pe)
		}
		c.Status(http.StatusOK)
		return
	}
	c.Status(http.StatusOK)
}
