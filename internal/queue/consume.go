package queue

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"opk-whatsapp-ai/internal/dedupe"
)

// Handler answers one job. It owns its own timeout and reports user-facing
// failures to the user itself; a panic makes the job retryable.
type Handler func(ctx context.Context, job Job)

// ConsumerOptions configure Consume.
type ConsumerOptions struct {
	// Workers is how many jobs are handled at once.
	Workers int
	// Lease is how long a claim on a message lasts; it should exceed the
	// longest a Handler can take, and match the SQS visibility timeout.
	Lease time.Duration
	// PerOrgLimit is how many jobs of one organization (business number)
	// run at once, so a slow organization cannot hold every worker. Its
	// other jobs wait without holding a worker. 0 means Workers (no limit).
	PerOrgLimit int
}

// maxPendingPerWorker bounds how many received jobs wait for a worker.
const maxPendingPerWorker = 50

// Consume receives jobs from q and runs handle for each message not
// already answered, until ctx is done and q reports ErrClosed. It then
// waits for in-flight jobs to finish and returns.
//
// For each job: claim the message ID in store (skip it if another worker
// has it or it was answered), handle it, mark it done, then acknowledge it
// in the queue. If the claim cannot be checked the job is left in the queue
// to be retried.
func Consume(ctx context.Context, q Queue, store dedupe.Store, opts ConsumerOptions, handle Handler) {
	if opts.Workers < 1 {
		opts.Workers = 1
	}

	limit := opts.PerOrgLimit
	if limit < 1 || limit > opts.Workers {
		limit = opts.Workers
	}
	sched := newScheduler(limit, opts.Workers*maxPendingPerWorker)

	var wg sync.WaitGroup
	for range opts.Workers {
		wg.Go(func() {
			for {
				d, ok := sched.take()
				if !ok {
					return
				}
				process(d, store, opts.Lease, handle)
				sched.finish(d)
			}
		})
	}

	backoff := time.Second
	for {
		batch, err := q.Receive(ctx)
		if errors.Is(err, ErrClosed) {
			break
		}
		if err != nil {
			log.Printf("queue: receive failed (retrying in %s): %v", backoff, err)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second

		for _, d := range batch {
			sched.add(d)
		}
	}

	sched.close()
	wg.Wait()
}

// opTimeout bounds each queue/store call made while processing a job.
const opTimeout = 10 * time.Second

func process(d Delivery, store dedupe.Store, lease time.Duration, handle Handler) {
	id := d.Job.Message.ID
	if id == "" {
		ack(d)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	ok, err := store.Claim(ctx, id, lease)
	cancel()
	if err != nil {
		// Leave the job in the queue; it will be retried.
		log.Printf("queue: cannot check message %s for duplicates: %v", id, err)
		return
	}
	if !ok {
		ack(d) // already answered, or another worker is answering it
		return
	}

	if err := safeHandle(handle, d.Job); err != nil {
		log.Printf("queue: message %s: %v; will retry", id, err)
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		if err := store.Release(ctx, id); err != nil {
			log.Printf("queue: release message %s: %v", id, err)
		}
		cancel()
		return
	}

	ctx, cancel = context.WithTimeout(context.Background(), opTimeout)
	if err := store.Done(ctx, id); err != nil {
		log.Printf("queue: mark message %s done: %v", id, err)
	}
	cancel()
	ack(d)
}

func safeHandle(handle Handler, job Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panicked: %v", r)
		}
	}()
	handle(context.Background(), job)
	return nil
}

func ack(d Delivery) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	if err := d.Ack(ctx); err != nil {
		log.Printf("queue: acknowledge message %s: %v", d.Job.Message.ID, err)
	}
}
