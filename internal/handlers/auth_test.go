package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/datasource"
)

type namedRunner string

func (n namedRunner) Run(_ context.Context, msg string) (string, error) {
	return string(n) + ": " + msg, nil
}

type downRunner struct{}

func (downRunner) Run(context.Context, string) (string, error) {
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
	}).RegisterRoutes(r)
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
