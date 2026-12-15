// Package queue holds incoming WhatsApp messages between the webhook, which
// only verifies and enqueues them so Meta gets its 200 at once, and the
// workers that answer them.
//
// A job stays in the queue until a worker acknowledges it. With SQS, a job
// whose worker crashed or was stopped mid-way becomes visible again and is
// answered by another worker; the in-memory queue only survives a graceful
// shutdown. Delivery is at-least-once, so workers pair the queue with a
// dedupe.Store.
package queue

import (
	"context"
	"errors"

	"opk-whatsapp-ai/internal/whatsapp"
)

// Job is one incoming WhatsApp message to answer.
type Job struct {
	// PhoneNumberID is the business number the message was sent to; the
	// worker uses it to find the organization.
	PhoneNumberID string           `json:"phone_number_id"`
	Message       whatsapp.Message `json:"message"`
}

// Delivery is a job handed to a worker. Call Ack once it has been handled;
// a delivery that is never acknowledged is redelivered (SQS) or dropped
// (memory).
type Delivery struct {
	Job Job
	ack func(ctx context.Context) error
}

// NewDelivery wraps a job with its acknowledgement function (for queue
// implementations and tests).
func NewDelivery(job Job, ack func(ctx context.Context) error) Delivery {
	return Delivery{Job: job, ack: ack}
}

// Ack removes the job from the queue.
func (d Delivery) Ack(ctx context.Context) error {
	if d.ack == nil {
		return nil
	}
	return d.ack(ctx)
}

// Queue stores jobs until a worker has handled them.
type Queue interface {
	// Enqueue adds a job. An error means the job was not stored, and the
	// webhook should answer non-200 so Meta delivers it again.
	Enqueue(ctx context.Context, job Job) error

	// Receive waits for jobs and returns up to a batch of them. It returns
	// an empty slice when nothing arrived within its polling window, and
	// ErrClosed when ctx is done and no more jobs will come.
	Receive(ctx context.Context) ([]Delivery, error)

	// Kind names the implementation, e.g. "memory" or "sqs".
	Kind() string
}

// ErrClosed is returned by Receive once the consumer is shutting down and
// no more jobs will be returned.
var ErrClosed = errors.New("queue closed")

// ErrFull is returned by Enqueue when the queue cannot take more jobs.
var ErrFull = errors.New("queue full")
