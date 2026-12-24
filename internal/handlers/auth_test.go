package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/conversation"
	"opk-whatsapp-ai/internal/datasource"
)

type namedRunner string

// RunForCaller answers "<org>: <message>", followed by the earlier
// questions it was given, if any.
func (n namedRunner) RunForCaller(_ context.Context, msg string, c agent.Caller) (string, error) {
	reply := string(n) + ": " + msg
	for _, t := range c.History {
		reply += " | after " + t.User
	}
	return reply, nil
}

type downRunner struct{}

func (downRunner) RunForCaller(context.Context, string, agent.Caller) (string, error) {
	return "", datasource.ErrUnavailable
}

func chatRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	keys := map[string]ChatOrg{
		"opk-key":    {ID: "opk", Agent: namedRunner("opk")},
		"school-key": {ID: "school", Agent: namedRunner("school")},
		"down-key":   {ID: "down", Agent: downRunner{}},
	}
	r := gin.New()
	NewChatHandler(func(k string) (ChatOrg, bool) {
		o, ok := keys[k]
		return o, ok
	}, conversation.New(conversation.DefaultIdle)).RegisterRoutes(r)
	return r
}

func chat(r *gin.Engine, header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestChatRejectsBadKeys(t *testing.T) {
	r := chatRouter()
	for _, h := range []string{"", "Bearer", "Bearer ", "Bearer nope", "opk-key", "Bearer opk-ke"} {
		if rec := chat(r, h, `{"message":"hi"}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("%q: status %d, want 401", h, rec.Code)
		}
	}
}

func TestChatKeyPicksOrganization(t *testing.T) {
	r := chatRouter()
	for key, want := range map[string]string{
		"opk-key":    `{"reply":"opk: hi"}`,
		"school-key": `{"reply":"school: hi"}`,
	} {
		rec := chat(r, "Bearer "+key, `{"message":"hi"}`)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %s, want %s", key, rec.Code, rec.Body.String(), want)
		}
	}
}

func TestChatOrgUnavailable(t *testing.T) {
	r := chatRouter()
	if rec := chat(r, "Bearer down-key", `{"message":"hi"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503", rec.Code)
	}
	if rec := chat(r, "Bearer opk-key", `{"message":"hi"}`); rec.Code != http.StatusOK {
		t.Errorf("other organization: status %d", rec.Code)
	}
}

func TestChatConversation(t *testing.T) {
	r := chatRouter()
	ask := func(key, body string) string {
		t.Helper()
		rec := chat(r, "Bearer "+key, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	ask("opk-key", `{"message":"q1","conversation_id":"c1"}`)
	if got := ask("opk-key", `{"message":"q2","conversation_id":"c1"}`); !strings.Contains(got, "q2 | after q1") || !strings.Contains(got, `"conversation_id":"c1"`) {
		t.Errorf("continued conversation = %s", got)
	}
	// No id: answered on its own, as before.
	if got := ask("opk-key", `{"message":"q3"}`); strings.Contains(got, "after") || strings.Contains(got, "conversation_id") {
		t.Errorf("message without conversation_id = %s", got)
	}
	// The same id in another organization is another conversation.
	if got := ask("school-key", `{"message":"q4","conversation_id":"c1"}`); strings.Contains(got, "after") {
		t.Errorf("other organization saw the conversation: %s", got)
	}

	if rec := chat(r, "Bearer opk-key", `{"message":"q","conversation_id":"bad id!"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid conversation_id: %d", rec.Code)
	}
}
