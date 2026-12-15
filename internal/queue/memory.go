package queue

import (
	"context"
	"time"
)

// Memory is an in-process queue for a single server. Jobs survive a
// graceful shutdown (the consumer drains them first) but not a crash; use
// SQS when that matters.
type Memory struct {
	ch   chan Job
	wait time.Duration
}

// NewMemory creates a queue holding up to capacity jobs.
func NewMemory(capacity int) *Memory {
	return &Memory{ch: make(chan Job, capacity), wait: 5 * time.Second}
}

func (m *Memory) Kind() string { return "memory" }

func (m *Memory) Enqueue(_ context.Context, job Job) error {
	select {
	case m.ch <- job:
		return nil
	default:
		return ErrFull
	}
}

// Receive returns one job at a time. After ctx is done it keeps returning
// queued jobs until the queue is empty, so a graceful shutdown answers
// every message already accepted, then it returns ErrClosed.
func (m *Memory) Receive(ctx context.Context) ([]Delivery, error) {
	if ctx.Err() != nil {
		select {
		case job := <-m.ch:
			return []Delivery{NewDelivery(job, nil)}, nil
		default:
			return nil, ErrClosed
		}
	}

	timer := time.NewTimer(m.wait)
	defer timer.Stop()

	select {
	case job := <-m.ch:
		return []Delivery{NewDelivery(job, nil)}, nil
	case <-timer.C:
		return nil, nil
	case <-ctx.Done():
		return m.Receive(ctx)
	}
}

// Len reports how many jobs are waiting.
func (m *Memory) Len() int { return len(m.ch) }
