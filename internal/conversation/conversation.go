// Package conversation remembers recent exchanges so the assistant can
// follow up on earlier messages ("and her attendance?").
//
// Conversations live only in memory: a restart forgets them all, and one
// left idle for longer than the store's idle time is deleted, not just
// ignored, so records shown to a parent or staff member don't linger.
package conversation

import (
	"context"
	"strings"
	"sync"
	"time"

	"opk-whatsapp-ai/internal/agent"
)

const (
	// DefaultIdle ends a conversation after this long without a message.
	DefaultIdle = 30 * time.Minute
	// maxTurns is how many earlier exchanges are kept.
	maxTurns = 10
	// maxChars bounds the text kept, so long answers don't crowd the
	// model's context; the oldest exchanges go first.
	maxChars = 12000
)

// Store keeps conversations by key. The key must identify both the
// organization and the person (and their identity there), so one person's
// conversation is never shown to anyone else. A nil *Store remembers
// nothing.
type Store struct {
	idle time.Duration
	now  func() time.Time

	mu    sync.Mutex
	items map[string]*entry
}

type entry struct {
	// turn holds one token: whoever takes it is answering a message of
	// this conversation, so a person's messages are answered in order.
	turn  chan struct{}
	turns []agent.Turn
	last  time.Time
	// users counts sessions using or waiting for the entry; an entry in
	// use is never swept.
	users int
}

// New returns a store whose conversations end after idle without a message.
func New(idle time.Duration) *Store {
	if idle <= 0 {
		idle = DefaultIdle
	}
	return &Store{idle: idle, now: time.Now, items: map[string]*entry{}}
}

// Session is one message's use of a conversation, between Begin and End.
type Session struct {
	s   *Store
	key string
	e   *entry
}

// Begin waits until no other message of the conversation is being answered,
// then returns a session for this one. Call End when done. It fails only if
// ctx ends while waiting.
func (s *Store) Begin(ctx context.Context, key string) (*Session, error) {
	if s == nil {
		return &Session{}, nil
	}
	s.mu.Lock()
	e := s.items[key]
	if e == nil {
		e = &entry{turn: make(chan struct{}, 1)}
		s.items[key] = e
	}
	e.users++
	s.mu.Unlock()

	select {
	case e.turn <- struct{}{}:
	case <-ctx.Done():
		s.mu.Lock()
		e.users--
		s.mu.Unlock()
		return nil, ctx.Err()
	}

	s.mu.Lock()
	if !e.last.IsZero() && s.now().Sub(e.last) > s.idle {
		e.turns = nil
	}
	s.mu.Unlock()
	return &Session{s: s, key: key, e: e}, nil
}

// History returns the earlier exchanges, oldest first.
func (c *Session) History() []agent.Turn {
	if c.e == nil {
		return nil
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return append([]agent.Turn(nil), c.e.turns...)
}

// Add records an exchange, dropping the oldest beyond the limits.
func (c *Session) Add(user, assistant string) {
	if c.e == nil {
		return
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	turns := append(c.e.turns, agent.Turn{User: user, Assistant: assistant})
	if len(turns) > maxTurns {
		turns = turns[len(turns)-maxTurns:]
	}
	for len(turns) > 1 && size(turns) > maxChars {
		turns = turns[1:]
	}
	c.e.turns = append([]agent.Turn(nil), turns...)
	c.e.last = c.s.now()
}

// Reset forgets the conversation.
func (c *Session) Reset() {
	if c.e == nil {
		return
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.e.turns = nil
	c.e.last = c.s.now()
}

// End lets the conversation's next message be answered.
func (c *Session) End() {
	if c.e == nil {
		return
	}
	c.s.mu.Lock()
	c.e.users--
	c.s.mu.Unlock()
	<-c.e.turn
	c.e = nil
}

// Sweep deletes conversations idle for longer than the idle time.
func (s *Store) Sweep() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, e := range s.items {
		if e.users == 0 && now.Sub(e.last) > s.idle {
			delete(s.items, k)
		}
	}
}

// Run sweeps every minute until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep()
		}
	}
}

// Len reports how many conversations are held.
func (s *Store) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

func size(turns []agent.Turn) int {
	n := 0
	for _, t := range turns {
		n += len(t.User) + len(t.Assistant)
	}
	return n
}

// IsReset reports whether text asks to start a new conversation.
func IsReset(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	t = strings.Trim(t, " .!?/")
	switch t {
	case "reset", "restart", "start over", "start again", "new chat", "new conversation", "clear", "clear chat":
		return true
	}
	return false
}
