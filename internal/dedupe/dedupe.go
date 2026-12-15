// Package dedupe makes sure each WhatsApp message is answered once, even
// though Meta may deliver a message several times and the queue may hand a
// job to more than one worker.
//
// A worker Claims a message ID before answering. The claim is a lease: if
// the worker dies, the lease expires and the redelivered job can be claimed
// again. After replying the worker marks the ID Done, and later claims for
// it fail for the retention period.
//
// There is a small window in which a message is answered twice: the reply
// was sent but the worker died before marking it Done.
package dedupe

import (
	"context"
	"sync"
	"time"
)

// Store records which messages are being or have been answered.
type Store interface {
	// Claim reports whether the caller may answer message id: true if it
	// has never been claimed, or if an earlier claim's lease expired before
	// it was marked done.
	Claim(ctx context.Context, id string, lease time.Duration) (bool, error)
	// Done marks id as answered.
	Done(ctx context.Context, id string) error
	// Release gives up a claim without marking it done, so the message can
	// be retried at once.
	Release(ctx context.Context, id string) error
	// Kind names the implementation, e.g. "memory" or "dynamodb".
	Kind() string
}

// Retention is how long answered message IDs are remembered.
const Retention = 7 * 24 * time.Hour

// Memory is an in-process Store for a single server; it forgets everything
// on restart.
type Memory struct {
	mu      sync.Mutex
	entries map[string]entry
	now     func() time.Time
	// retention is how long done IDs are kept (Retention by default).
	retention time.Duration
}

type entry struct {
	done       bool
	leaseUntil time.Time
	expires    time.Time
}

func NewMemory() *Memory {
	return &Memory{entries: map[string]entry{}, now: time.Now, retention: Retention}
}

func (m *Memory) Kind() string { return "memory" }

func (m *Memory) Claim(_ context.Context, id string, lease time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.sweep(now)

	if e, ok := m.entries[id]; ok {
		if e.done || now.Before(e.leaseUntil) {
			return false, nil
		}
	}
	m.entries[id] = entry{leaseUntil: now.Add(lease), expires: now.Add(m.retention)}
	return true, nil
}

func (m *Memory) Done(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.entries[id] = entry{done: true, expires: now.Add(m.retention)}
	return nil
}

func (m *Memory) Release(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok && !e.done {
		delete(m.entries, id)
	}
	return nil
}

// sweep drops expired entries once the map grows, bounding memory.
func (m *Memory) sweep(now time.Time) {
	if len(m.entries) < 10000 {
		return
	}
	for id, e := range m.entries {
		if now.After(e.expires) {
			delete(m.entries, id)
		}
	}
}
