package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/tools"
)

// TestHistoryIsSentInOrder checks a follow-up reaches the model after the
// earlier exchanges, with the note on how to use them.
func TestHistoryIsSentInOrder(t *testing.T) {
	var got []llm.Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []llm.Message `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		got = req.Messages
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"She was absent once."}}]}`)
	}))
	defer srv.Close()

	a := New(llm.NewClient("key", srv.URL, "model"), tools.NewRegistry(), nil, "GHS", "")
	reply, err := a.RunForCaller(context.Background(), "And her attendance?", Caller{
		History: []Turn{{User: "How much does Ama owe?", Assistant: "Ama owes GHS 450."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply != "She was absent once." {
		t.Errorf("reply = %q", reply)
	}

	want := []struct{ role, content string }{
		{"user", "How much does Ama owe?"},
		{"assistant", "Ama owes GHS 450."},
		{"user", "And her attendance?"},
	}
	if len(got) != 4 || got[0].Role != "system" {
		t.Fatalf("messages = %+v", got)
	}
	for i, w := range want {
		if got[i+1].Role != w.role || got[i+1].Content != w.content {
			t.Errorf("message %d = %s %q, want %s %q", i+1, got[i+1].Role, got[i+1].Content, w.role, w.content)
		}
	}
	if !strings.Contains(got[0].Content, "This conversation is continuing") {
		t.Error("system prompt lacks the note on earlier messages")
	}

	// A new conversation has no such note.
	if _, err := a.RunForCaller(context.Background(), "Hi", Caller{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || strings.Contains(got[0].Content, "This conversation is continuing") {
		t.Errorf("new conversation messages = %+v", got)
	}
}
