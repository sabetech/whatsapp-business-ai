package conversation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestStore() (*Store, *clock) {
	c := &clock{t: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}
	s := New(30 * time.Minute)
	s.now = c.now
	return s, c
}

func exchange(t *testing.T, s *Store, key, user, assistant string) int {
	t.Helper()
	c, err := s.Begin(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer c.End()
	n := len(c.History())
	c.Add(user, assistant)
	return n
}

func TestRemembersPerKey(t *testing.T) {
	s, _ := newTestStore()
	if n := exchange(t, s, "a", "q1", "a1"); n != 0 {
		t.Fatalf("new conversation has %d turns", n)
	}
	exchange(t, s, "a", "q2", "a2")
	if n := exchange(t, s, "b", "other", "x"); n != 0 {
		t.Fatalf("another key sees %d turns", n)
	}

	c, _ := s.Begin(context.Background(), "a")
	h := c.History()
	c.End()
	if len(h) != 2 || h[0].User != "q1" || h[1].Assistant != "a2" {
		t.Fatalf("history = %+v", h)
	}
}

func TestLimits(t *testing.T) {
	s, _ := newTestStore()
	for i := range 15 {
		exchange(t, s, "a", "q", strings.Repeat("x", i))
	}
	c, _ := s.Begin(context.Background(), "a")
	h := c.History()
	c.End()
	if len(h) != maxTurns || h[len(h)-1].Assistant != strings.Repeat("x", 14) {
		t.Fatalf("kept %d turns, last %q", len(h), h[len(h)-1].Assistant)
	}

	big := strings.Repeat("y", maxChars/2)
	for range 3 {
		exchange(t, s, "b", "q", big)
	}
	c, _ = s.Begin(context.Background(), "b")
	h = c.History()
	c.End()
	if size(h) > maxChars || len(h) != 1 {
		t.Fatalf("kept %d turns, %d chars", len(h), size(h))
	}
}

func TestIdleConversationEndsAndIsDeleted(t *testing.T) {
	s, clk := newTestStore()
	exchange(t, s, "a", "q1", "a1")

	clk.advance(29 * time.Minute)
	if n := exchange(t, s, "a", "q2", "a2"); n != 1 {
		t.Fatalf("after 29 minutes: %d turns, want 1", n)
	}

	clk.advance(31 * time.Minute)
	s.Sweep()
	if s.Len() != 0 {
		t.Fatalf("idle conversation not deleted")
	}
	if n := exchange(t, s, "a", "q3", "a3"); n != 0 {
		t.Fatalf("after 31 idle minutes: %d turns, want a fresh start", n)
	}

	// Even unswept, an idle conversation starts fresh.
	clk.advance(31 * time.Minute)
	if n := exchange(t, s, "a", "q4", "a4"); n != 0 {
		t.Fatalf("unswept idle conversation kept %d turns", n)
	}
}

func TestReset(t *testing.T) {
	s, _ := newTestStore()
	exchange(t, s, "a", "q1", "a1")
	c, _ := s.Begin(context.Background(), "a")
	c.Reset()
	c.End()
	if n := exchange(t, s, "a", "q2", "a2"); n != 0 {
		t.Fatalf("after reset: %d turns", n)
	}
}

func TestMessagesOfOneConversationTakeTurns(t *testing.T) {
	s, _ := newTestStore()
	first, _ := s.Begin(context.Background(), "a")

	got := make(chan int)
	go func() {
		c, err := s.Begin(context.Background(), "a")
		if err != nil {
			got <- -1
			return
		}
		got <- len(c.History())
		c.End()
	}()

	// Another conversation is not held up.
	other, err := s.Begin(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	other.End()

	select {
	case <-got:
		t.Fatal("second message started before the first finished")
	case <-time.After(50 * time.Millisecond):
	}
	first.Add("q1", "a1")
	first.End()
	if n := <-got; n != 1 {
		t.Fatalf("second message saw %d turns, want the first's answer", n)
	}

	// Waiting gives up with the context, and a busy conversation is never swept.
	busy, _ := s.Begin(context.Background(), "c")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Begin(ctx, "c"); err == nil {
		t.Fatal("Begin did not give up")
	}
	s.now = func() time.Time { return time.Now().Add(time.Hour * 24 * 365) }
	s.Sweep()
	if _, ok := s.items["c"]; !ok {
		t.Fatal("conversation in use was swept")
	}
	busy.End()
}

func TestNilStoreRemembersNothing(t *testing.T) {
	var s *Store
	c, err := s.Begin(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	c.Add("q", "a")
	c.Reset()
	if h := c.History(); len(h) != 0 {
		t.Fatalf("history = %v", h)
	}
	c.End()
	s.Sweep()
}

func TestIsReset(t *testing.T) {
	for _, s := range []string{"reset", " Reset ", "START OVER", "new chat.", "/reset", "clear!"} {
		if !IsReset(s) {
			t.Errorf("%q not taken as reset", s)
		}
	}
	for _, s := range []string{"reset my password", "how do I start over a term?", "clearance"} {
		if IsReset(s) {
			t.Errorf("%q taken as reset", s)
		}
	}
}
