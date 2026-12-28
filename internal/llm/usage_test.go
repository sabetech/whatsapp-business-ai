package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUsageIsCounted(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req["usage"]; ok {
			t.Error("usage accounting must only be requested from OpenRouter")
		}
		if calls == 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.0003}}`))
	}))
	defer srv.Close()

	c := NewClient("key", srv.URL, "m")
	ctx, u := WithUsage(context.Background())
	if _, err := c.Chat(ctx, []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(ctx, []Message{{Role: "user", Content: "hi"}}); err == nil {
		t.Fatal("want an error for HTTP 429")
	}
	got := u.Snapshot()
	if got.Calls != 2 || got.FailedCalls != 1 || got.PromptTokens != 100 || got.CompletionTokens != 20 || got.Cost != 0.0003 {
		t.Fatalf("usage = %+v", got)
	}

	// Without WithUsage nothing is counted, and nothing breaks.
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
}
