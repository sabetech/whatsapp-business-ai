package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/monitor"
	"opk-whatsapp-ai/internal/users"
)

func TestAdminDashboard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := monitor.Open(":memory:")
	defer m.Close()
	m.Record(monitor.Event{Org: "school", Channel: "whatsapp", Outcome: monitor.AgentFailed, Error: "HTTP 429"})

	r := gin.New()
	NewAdminHandler("a-long-dashboard-password", m, AdminSources{
		Orgs: func() []AdminOrg {
			return []AdminOrg{{ID: "school", Name: "School", Up: false, LastError: "i/o timeout"}}
		},
		System: func() map[string]any { return map[string]any{"version": "abc123"} },
	}).RegisterRoutes(r)

	get := func(path, pass string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if pass != "" {
			req.SetBasicAuth("admin", pass)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	if w := get("/admin", ""); w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("no password: %d", w.Code)
	}
	if w := get("/admin/api/overview", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", w.Code)
	}

	w := get("/admin", "a-long-dashboard-password")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Assistant monitoring") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("page: %d", w.Code)
	}

	w = get("/admin/api/overview?range=1h", "a-long-dashboard-password")
	if w.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Orgs    []AdminOrg      `json:"orgs"`
		System  map[string]any  `json:"system"`
		Summary monitor.Summary `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Orgs) != 1 || out.Orgs[0].LastError != "i/o timeout" || out.System["version"] != "abc123" || out.Summary.Totals.Failed != 1 {
		t.Fatalf("overview = %+v", out)
	}
	if w := get("/admin/api/overview?range=1y", "a-long-dashboard-password"); w.Code != http.StatusBadRequest {
		t.Fatalf("bad range: %d", w.Code)
	}
}

type failingAgent struct{}

func (failingAgent) RunForCaller(context.Context, string, agent.Caller) (string, error) {
	return "", errors.New("OpenRouter returned HTTP 429: rate limited")
}

func TestWhatsAppOutcomesAreRecorded(t *testing.T) {
	m := monitor.Open(":memory:")
	defer m.Close()
	msgr := &fakeMessenger{}
	u := fakeUsers{
		"233241234567": {ID: "u1", Name: "Ama", Role: "Admin", Kind: users.KindStaff},
		"233200000001": {ID: "u2", Name: "Kofi", Role: "Teacher", Kind: users.KindStaff},
	}
	r, h := newTestHandler(map[string]WhatsAppOrg{
		"pn": {ID: "school", Messenger: msgr, Users: u, AgentFor: func(u *users.User) (Responder, error) {
			if u.ID == "u2" {
				return failingAgent{}, nil
			}
			return &fakeAgent{}, nil
		}},
	})
	h.SetMonitor(m)
	send := func(body, sig string) {
		t.Helper()
		post(r, body, sig)
		h.Wait()
	}

	send(textWebhook("233241234567", "m1", "hello"), sign(textWebhook("233241234567", "m1", "hello")))
	send(textWebhook("233200000001", "m2", "hello"), sign(textWebhook("233200000001", "m2", "hello")))
	send(textWebhook("233209999999", "m3", "hello"), sign(textWebhook("233209999999", "m3", "hello")))
	send(textWebhook("233241234567", "m4", "hi"), "sha256=bad")

	s, err := m.Summarize(context.Background(), "1h")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, o := range s.Outcomes {
		got[o.Outcome] += o.Count
	}
	want := map[string]int{monitor.Answered: 1, monitor.AgentFailed: 1, monitor.NotRegistered: 1, monitor.WebhookRefused: 1}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	for _, e := range s.Recent {
		if strings.Contains(e.User, "1234567") || strings.Contains(e.Error, "hello") {
			t.Errorf("event leaks a full number or message text: %+v", e)
		}
	}
	var failed monitor.EventView
	for _, e := range s.RecentFailures {
		if e.Outcome == monitor.AgentFailed {
			failed = e
		}
	}
	if failed.Role != "Teacher" || !strings.Contains(failed.Error, "429") || failed.Org != "school" {
		t.Errorf("failure = %+v", failed)
	}
}
