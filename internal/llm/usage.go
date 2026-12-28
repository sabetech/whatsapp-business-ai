package llm

import (
	"context"
	"sync"
)

// Counts are the model calls made while answering one message.
type Counts struct {
	Calls            int
	FailedCalls      int
	PromptTokens     int
	CompletionTokens int
	// Cost in US dollars, as OpenRouter reports it (0 if not reported).
	Cost float64
}

// Usage adds up Counts; it is safe for concurrent use.
type Usage struct {
	mu sync.Mutex
	c  Counts
}

type usageKey struct{}

// WithUsage returns a context whose model calls are counted in the
// returned Usage.
func WithUsage(ctx context.Context) (context.Context, *Usage) {
	u := &Usage{}
	return context.WithValue(ctx, usageKey{}, u), u
}

func usageFrom(ctx context.Context) *Usage {
	u, _ := ctx.Value(usageKey{}).(*Usage)
	return u
}

// Snapshot returns the counts so far.
func (u *Usage) Snapshot() Counts {
	if u == nil {
		return Counts{}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.c
}

func (u *Usage) update(f func(c *Counts)) {
	if u != nil {
		u.mu.Lock()
		f(&u.c)
		u.mu.Unlock()
	}
}

func (u *Usage) call() { u.update(func(c *Counts) { c.Calls++ }) }
func (u *Usage) fail() { u.update(func(c *Counts) { c.FailedCalls++ }) }

func (u *Usage) add(prompt, completion int, cost float64) {
	u.update(func(c *Counts) {
		c.PromptTokens += prompt
		c.CompletionTokens += completion
		c.Cost += cost
	})
}
