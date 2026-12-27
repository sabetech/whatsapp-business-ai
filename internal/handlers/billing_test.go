package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/billing"
	"opk-whatsapp-ai/internal/users"
)

type fakeGate struct {
	mu       sync.Mutex
	decision billing.Decision
	answered int
}

func (f *fakeGate) Gate(context.Context, string, *users.User) (billing.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.decision, nil
}

func (f *fakeGate) Answered(context.Context, string, *users.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered++
}

func TestWhatsAppSubscription(t *testing.T) {
	m := &fakeMessenger{}
	a := &fakeAgent{}
	gate := &fakeGate{decision: billing.Decision{Reply: "Please subscribe: https://pay.test/1"}}
	u := fakeUsers{"233241234567": {ID: "parent:1", Role: "parent", Kind: users.KindParent, StudentIDs: []int64{1}}}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn": {ID: "school", Messenger: m, Users: u, AgentFor: agentFor(a), Billing: gate},
	})
	send := func(id string) {
		t.Helper()
		body := textWebhook("233241234567", id, "How much do I owe?")
		if code := post(r, body, sign(body)); code != http.StatusOK {
			t.Fatalf("post: %d", code)
		}
		h.Wait()
	}

	send("m1")
	if len(a.callers) != 0 {
		t.Fatal("a parent without a subscription reached the assistant")
	}
	if got := m.sent["233241234567"]; len(got) != 1 || got[0] != "Please subscribe: https://pay.test/1" {
		t.Fatalf("sent = %q", got)
	}

	gate.mu.Lock()
	gate.decision = billing.Decision{Allowed: true, Note: "Reminder: ends soon."}
	gate.mu.Unlock()
	send("m2")
	got := m.sent["233241234567"]
	if want := "answer to: How much do I owe?\n\nReminder: ends soon."; got[len(got)-1] != want {
		t.Fatalf("reply = %q, want %q", got[len(got)-1], want)
	}
	if gate.answered != 1 {
		t.Fatalf("answered = %d", gate.answered)
	}
	// The note is not part of the remembered conversation.
	send("m3")
	if h := a.callers[1].History; len(h) != 1 || strings.Contains(h[0].Assistant, "Reminder") {
		t.Fatalf("history = %+v", h)
	}
}

type fakeConfirmer struct {
	refs   map[string][2]string // reference -> number, message
	err    error
	called []string
}

func (f *fakeConfirmer) Confirm(_ context.Context, ref string) (string, string, error) {
	f.called = append(f.called, ref)
	if f.err != nil {
		return "", "", f.err
	}
	r, ok := f.refs[ref]
	if !ok {
		return "", "", billing.ErrUnknownPayment
	}
	return r[0], r[1], nil
}

func paystackSign(body, secret string) string {
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestPaystackWebhook(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := &fakeMessenger{}
	conf := &fakeConfirmer{refs: map[string][2]string{"school-1": {"233241234567", "Thank you"}}}
	other := &fakeConfirmer{refs: map[string][2]string{}}
	r := gin.New()
	NewPaystackHandler([]PaystackOrg{
		{ID: "other", Secret: "sk_shared", Payments: other, Messenger: &fakeMessenger{}},
		{ID: "school", Secret: "sk_shared", Payments: conf, Messenger: m},
	}).RegisterRoutes(r)

	post := func(body, sig string) int {
		req := httptest.NewRequest(http.MethodPost, "/webhook/paystack", strings.NewReader(body))
		req.Header.Set("X-Paystack-Signature", sig)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	paid := func(ref string) string {
		return `{"event":"charge.success","data":{"reference":"` + ref + `","status":"success","amount":1000,"currency":"GHS"}}`
	}

	if code := post(paid("school-1"), paystackSign(paid("school-1"), "wrong")); code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d", code)
	}
	if len(conf.called) != 0 {
		t.Fatal("unsigned webhook was acted on")
	}

	// Organizations sharing an account: the one that knows the payment
	// completes it and thanks the parent.
	body := paid("school-1")
	if code := post(body, paystackSign(body, "sk_shared")); code != http.StatusOK {
		t.Fatalf("paid: %d", code)
	}
	if got := m.sent["233241234567"]; len(got) != 1 || got[0] != "Thank you" {
		t.Fatalf("sent = %q", got)
	}

	// Payments made elsewhere on the account, and other events, are ignored.
	for _, b := range []string{paid("shop-9"), `{"event":"transfer.success","data":{"reference":"x"}}`} {
		if code := post(b, paystackSign(b, "sk_shared")); code != http.StatusOK {
			t.Fatalf("%s: %d", b, code)
		}
	}

	// A failure asks Paystack to send the webhook again.
	conf.err = errors.New("database locked")
	if code := post(body, paystackSign(body, "sk_shared")); code != http.StatusInternalServerError {
		t.Fatalf("failure: %d", code)
	}
}
