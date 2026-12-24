package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/conversation"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/dedupe"
	"opk-whatsapp-ai/internal/queue"
	"opk-whatsapp-ai/internal/users"
)

type fakeMessenger struct {
	mu   sync.Mutex
	sent map[string][]string
	read []string
}

func (f *fakeMessenger) SendText(_ context.Context, to, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent == nil {
		f.sent = map[string][]string{}
	}
	f.sent[to] = append(f.sent[to], body)
	return nil
}

func (f *fakeMessenger) MarkRead(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, id)
	return nil
}

type fakeUsers map[string]*users.User

func (f fakeUsers) FindByPhone(_ context.Context, number string) (*users.User, error) {
	return f[number], nil
}

type fakeAgent struct {
	mu      sync.Mutex
	callers []agent.Caller
}

func (f *fakeAgent) RunForCaller(_ context.Context, msg string, c agent.Caller) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callers = append(f.callers, c)
	return "answer to: " + msg, nil
}

// agentFor answers every user with a.
func agentFor(a Responder) func(*users.User) (Responder, error) {
	return func(*users.User) (Responder, error) { return a, nil }
}

const testSecret = "app-secret"

func sign(body string) string {
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func textWebhook(from, id, text string) string {
	return textWebhookTo("pn", from, id, text)
}

func textWebhookTo(phoneNumberID, from, id, text string) string {
	return `{"object":"whatsapp_business_account","entry":[{"id":"1","changes":[{"field":"messages","value":{
		"messaging_product":"whatsapp","metadata":{"phone_number_id":"` + phoneNumberID + `"},
		"messages":[{"from":"` + from + `","id":"` + id + `","timestamp":"1","type":"text","text":{"body":"` + text + `"}}]}}]}]}`
}

// testHandler runs the webhook with the real memory queue and duplicate
// check; Wait answers everything queued so far.
type testHandler struct {
	*WhatsAppHandler
	q     *queue.Memory
	store *dedupe.Memory
}

func newTestHandler(orgs map[string]WhatsAppOrg) (*gin.Engine, *testHandler) {
	gin.SetMode(gin.TestMode)
	q := queue.NewMemory(100)
	h := &testHandler{
		WhatsAppHandler: NewWhatsAppHandler(orgs, q, "verify-me", testSecret, conversation.New(conversation.DefaultIdle)),
		q:               q,
		store:           dedupe.NewMemory(),
	}
	r := gin.New()
	h.RegisterRoutes(r)
	return r, h
}

// Wait drains the queue: with a cancelled context, Consume answers every
// queued job and returns.
func (h *testHandler) Wait() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	queue.Consume(ctx, h.q, h.store, queue.ConsumerOptions{Workers: 2, Lease: time.Minute}, h.Process)
}

func setup() (*gin.Engine, *testHandler, *fakeMessenger, *fakeAgent) {
	m := &fakeMessenger{}
	a := &fakeAgent{}
	u := fakeUsers{"233241234567": {ID: "u1", Name: "Ama", Role: "sales_manager"}}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn": {ID: "opk", Messenger: m, Users: u, AgentFor: agentFor(a)},
	})
	return r, h, m, a
}

func post(r *gin.Engine, body, signature string) int {
	req := httptest.NewRequest(http.MethodPost, "/webhook/whatsapp", strings.NewReader(body))
	if signature != "" {
		req.Header.Set("X-Hub-Signature-256", signature)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

func TestWhatsAppVerify(t *testing.T) {
	r, _, _, _ := setup()

	for _, tc := range []struct {
		query string
		code  int
		body  string
	}{
		{"hub.mode=subscribe&hub.verify_token=verify-me&hub.challenge=123", http.StatusOK, "123"},
		{"hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=123", http.StatusForbidden, ""},
		{"hub.mode=other&hub.verify_token=verify-me&hub.challenge=123", http.StatusForbidden, ""},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/webhook/whatsapp?"+tc.query, nil))
		if rec.Code != tc.code || rec.Body.String() != tc.body {
			t.Errorf("%s: got %d %q", tc.query, rec.Code, rec.Body.String())
		}
	}
}

func TestWhatsAppRejectsBadSignature(t *testing.T) {
	r, h, m, _ := setup()
	body := textWebhook("233241234567", "wamid.1", "hello")

	if code := post(r, body, ""); code != http.StatusUnauthorized {
		t.Errorf("missing signature: %d", code)
	}
	if code := post(r, body, sign(body+"tampered")); code != http.StatusUnauthorized {
		t.Errorf("wrong signature: %d", code)
	}
	h.Wait()
	if len(m.sent) != 0 {
		t.Error("should not reply to unsigned webhooks")
	}
}

func TestWhatsAppRegisteredUserGetsAnswer(t *testing.T) {
	r, h, m, a := setup()
	body := textWebhook("233241234567", "wamid.2", "total sales today?")

	if code := post(r, body, sign(body)); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	// Duplicate delivery must be ignored, whether it arrives before or
	// after the first copy was answered.
	post(r, body, sign(body))
	h.Wait()
	post(r, body, sign(body))
	h.Wait()

	got := m.sent["233241234567"]
	if len(got) != 1 || got[0] != "answer to: total sales today?" {
		t.Errorf("sent = %v", got)
	}
	if len(a.callers) != 1 || a.callers[0].Name != "Ama" || a.callers[0].Channel != "whatsapp" {
		t.Errorf("callers = %+v", a.callers)
	}
	if len(m.read) != 1 {
		t.Errorf("read receipts = %v", m.read)
	}
}

func TestWhatsAppUnregisteredSenderDenied(t *testing.T) {
	r, h, m, a := setup()
	body := textWebhook("233200000000", "wamid.3", "show me all customers")

	post(r, body, sign(body))
	h.Wait()

	if got := m.sent["233200000000"]; len(got) != 1 || got[0] != msgNotRegistered {
		t.Errorf("sent = %v", got)
	}
	if len(a.callers) != 0 {
		t.Error("agent must not run for unregistered senders")
	}
}

func TestWhatsAppIgnoresOtherBusinessNumbers(t *testing.T) {
	r, h, m, a := setup()
	body := strings.Replace(textWebhook("233241234567", "wamid.4", "hello"), `"phone_number_id":"pn"`, `"phone_number_id":"other"`, 1)

	if code := post(r, body, sign(body)); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	h.Wait()

	if len(m.sent) != 0 || len(a.callers) != 0 {
		t.Errorf("message for another number was processed: sent=%v callers=%v", m.sent, a.callers)
	}
}

// Two organizations on one service: each business number reaches only its
// own organization's users, agent and sender.
func TestWhatsAppRoutesByBusinessNumber(t *testing.T) {
	opkM, opkA := &fakeMessenger{}, &fakeAgent{}
	schM, schA := &fakeMessenger{}, &fakeAgent{}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn-opk": {ID: "opk", Messenger: opkM, AgentFor: agentFor(opkA),
			Users: fakeUsers{"233241234567": {ID: "u1", Name: "Ama", Role: "sales_manager"}}},
		"pn-school": {ID: "school", Messenger: schM, AgentFor: agentFor(schA),
			Users: fakeUsers{"233209999999": {ID: "p1", Name: "Kofi", Role: "parent"}}},
	})

	send := func(pn, from, id string) {
		body := textWebhookTo(pn, from, id, "hello")
		if code := post(r, body, sign(body)); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	}
	send("pn-school", "233209999999", "wamid.s1") // parent -> school
	send("pn-opk", "233241234567", "wamid.o1")    // OPK user -> OPK
	send("pn-school", "233241234567", "wamid.x1") // OPK user -> school number
	h.Wait()

	if len(schA.callers) != 1 || schA.callers[0].Name != "Kofi" {
		t.Errorf("school agent callers = %+v", schA.callers)
	}
	if len(opkA.callers) != 1 || opkA.callers[0].Name != "Ama" {
		t.Errorf("OPK agent callers = %+v", opkA.callers)
	}
	// The OPK user is not registered with the school, so the school number
	// must refuse them rather than fall back to OPK.
	if got := schM.sent["233241234567"]; len(got) != 1 || got[0] != msgNotRegistered {
		t.Errorf("school reply to OPK user = %v", got)
	}
	if got := opkM.sent["233209999999"]; len(got) != 0 {
		t.Errorf("OPK number sent to the parent: %v", got)
	}
}

// A full queue must make the webhook fail so Meta delivers it again.
func TestWhatsAppQueueFullAsksMetaToRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewWhatsAppHandler(map[string]WhatsAppOrg{"pn": {ID: "opk"}}, queue.NewMemory(1), "verify-me", testSecret, nil)
	r := gin.New()
	h.RegisterRoutes(r)

	first := textWebhook("233241234567", "wamid.q1", "one")
	second := textWebhook("233241234567", "wamid.q2", "two")
	if code := post(r, first, sign(first)); code != http.StatusOK {
		t.Fatalf("first: %d", code)
	}
	if code := post(r, second, sign(second)); code != http.StatusServiceUnavailable {
		t.Errorf("second (queue full): %d, want 503", code)
	}
}

// A registered user the organization refuses (e.g. a staff role that is not
// allowed) gets the not-registered reply and no agent runs.
func TestWhatsAppNotPermittedUser(t *testing.T) {
	m := &fakeMessenger{}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn": {ID: "school", Messenger: m,
			Users: fakeUsers{"233241234567": {ID: "staff:2", Role: "Driver", Kind: users.KindStaff}},
			AgentFor: func(*users.User) (Responder, error) {
				return nil, users.ErrNotPermitted
			}},
	})
	body := textWebhook("233241234567", "wamid.np", "fees for class 1?")
	post(r, body, sign(body))
	h.Wait()

	if got := m.sent["233241234567"]; len(got) != 1 || got[0] != msgNotRegistered {
		t.Errorf("sent = %v", got)
	}
}

type downUsers struct{}

func (downUsers) FindByPhone(context.Context, string) (*users.User, error) {
	return nil, datasource.ErrUnavailable
}

// One organization's data source being down must not affect another's
// users, and its own users get a notice at once.
func TestWhatsAppOrgOutageIsIsolated(t *testing.T) {
	opkM, opkA := &fakeMessenger{}, &fakeAgent{}
	schM, schA := &fakeMessenger{}, &fakeAgent{}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn-opk": {ID: "opk", Messenger: opkM, AgentFor: agentFor(opkA),
			Users: fakeUsers{"233241234567": {ID: "u1", Name: "Ama"}}},
		"pn-school": {ID: "school", Messenger: schM, AgentFor: agentFor(schA), Users: downUsers{}},
	})

	for _, m := range [][3]string{
		{"pn-school", "233209999999", "wamid.s1"},
		{"pn-opk", "233241234567", "wamid.o1"},
	} {
		body := textWebhookTo(m[0], m[1], m[2], "hello")
		if code := post(r, body, sign(body)); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	}
	h.Wait()

	if got := schM.sent["233209999999"]; len(got) != 1 || got[0] != msgUnavailable {
		t.Errorf("school reply = %v, want the unavailable notice", got)
	}
	if len(schA.callers) != 0 {
		t.Error("school agent ran while its data source was down")
	}
	if got := opkM.sent["233241234567"]; len(got) != 1 || got[0] != "answer to: hello" {
		t.Errorf("OPK reply = %v", got)
	}
}

func TestWhatsAppConversationContinues(t *testing.T) {
	m := &fakeMessenger{}
	a := &fakeAgent{}
	u := fakeUsers{
		"233241234567": {ID: "u1", Name: "Ama", Role: "staff"},
		"233200000000": {ID: "u2", Name: "Kofi", Role: "staff"},
	}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn": {ID: "opk", Messenger: m, Users: u, AgentFor: agentFor(a)},
	})
	send := func(from, id, text string) {
		t.Helper()
		body := textWebhook(from, id, text)
		if code := post(r, body, sign(body)); code != http.StatusOK {
			t.Fatalf("post: %d", code)
		}
		h.Wait()
	}
	history := func(i int) []agent.Turn {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.callers[i].History
	}

	send("233241234567", "m1", "How much does Ama owe?")
	send("233241234567", "m2", "And her attendance?")
	if h := history(1); len(h) != 1 || h[0].User != "How much does Ama owe?" || h[0].Assistant != "answer to: How much does Ama owe?" {
		t.Fatalf("follow-up history = %+v", h)
	}

	// Someone else's conversation is their own.
	send("233200000000", "m3", "Hello")
	if h := history(2); len(h) != 0 {
		t.Fatalf("another person saw %+v", h)
	}

	// "reset" clears it without asking the assistant.
	send("233241234567", "m4", "Start over")
	a.mu.Lock()
	calls := len(a.callers)
	a.mu.Unlock()
	if calls != 3 {
		t.Fatalf("reset reached the assistant")
	}
	if got := m.sent["233241234567"]; got[len(got)-1] != msgReset {
		t.Fatalf("reset reply = %q", got[len(got)-1])
	}
	send("233241234567", "m5", "Who owes the most?")
	if h := history(3); len(h) != 0 {
		t.Fatalf("after reset history = %+v", h)
	}
}
