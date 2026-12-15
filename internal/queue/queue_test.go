package queue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"opk-whatsapp-ai/internal/dedupe"
	"opk-whatsapp-ai/internal/whatsapp"
)

func job(id string) Job {
	return Job{PhoneNumberID: "pn", Message: whatsapp.Message{ID: id, From: "233241234567", Type: "text"}}
}

// listQueue returns its deliveries once, then reports closed.
type listQueue struct {
	batches [][]Delivery
}

func (l *listQueue) Kind() string                       { return "list" }
func (l *listQueue) Enqueue(context.Context, Job) error { return nil }
func (l *listQueue) Receive(context.Context) ([]Delivery, error) {
	if len(l.batches) == 0 {
		return nil, ErrClosed
	}
	b := l.batches[0]
	l.batches = l.batches[1:]
	return b, nil
}

type ackCounter struct{ n atomic.Int32 }

func (a *ackCounter) delivery(j Job) Delivery {
	return NewDelivery(j, func(context.Context) error { a.n.Add(1); return nil })
}

func TestConsumeAnswersEachMessageOnce(t *testing.T) {
	var acks ackCounter
	q := &listQueue{batches: [][]Delivery{
		{acks.delivery(job("a")), acks.delivery(job("b")), acks.delivery(job("a"))},
		{acks.delivery(job("b")), acks.delivery(job(""))},
	}}

	var mu sync.Mutex
	handled := map[string]int{}
	Consume(context.Background(), q, dedupe.NewMemory(), ConsumerOptions{Workers: 3, Lease: time.Minute},
		func(_ context.Context, j Job) {
			mu.Lock()
			handled[j.Message.ID]++
			mu.Unlock()
		})

	if handled["a"] != 1 || handled["b"] != 1 || len(handled) != 2 {
		t.Errorf("handled = %v", handled)
	}
	// Every delivery, duplicates and the empty ID included, is removed.
	if acks.n.Load() != 5 {
		t.Errorf("acks = %d, want 5", acks.n.Load())
	}
}

func TestConsumePanicLeavesJobForRetry(t *testing.T) {
	var acks ackCounter
	store := dedupe.NewMemory()
	q := &listQueue{batches: [][]Delivery{{acks.delivery(job("p"))}}}

	Consume(context.Background(), q, store, ConsumerOptions{Workers: 1, Lease: time.Hour},
		func(context.Context, Job) { panic("boom") })

	if acks.n.Load() != 0 {
		t.Error("a job whose handler panicked was acknowledged")
	}
	// The claim was released, so the redelivered job can be claimed at once.
	if ok, _ := store.Claim(context.Background(), "p", time.Hour); !ok {
		t.Error("claim not released after panic")
	}
}

type failingStore struct{ dedupe.Store }

func (failingStore) Claim(context.Context, string, time.Duration) (bool, error) {
	return false, errors.New("table unavailable")
}

func TestConsumeStoreOutageLeavesJobForRetry(t *testing.T) {
	var acks ackCounter
	q := &listQueue{batches: [][]Delivery{{acks.delivery(job("s"))}}}
	called := false

	Consume(context.Background(), q, failingStore{dedupe.NewMemory()}, ConsumerOptions{Workers: 1, Lease: time.Minute},
		func(context.Context, Job) { called = true })

	if called || acks.n.Load() != 0 {
		t.Errorf("called=%v acks=%d; job must stay queued untouched", called, acks.n.Load())
	}
}

// The memory queue answers everything already accepted before a graceful
// shutdown completes.
func TestMemoryDrainsOnShutdown(t *testing.T) {
	q := NewMemory(10)
	for _, id := range []string{"1", "2", "3"} {
		if err := q.Enqueue(context.Background(), job(id)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var n atomic.Int32
	Consume(ctx, q, dedupe.NewMemory(), ConsumerOptions{Workers: 2, Lease: time.Minute},
		func(context.Context, Job) { n.Add(1) })
	if n.Load() != 3 || q.Len() != 0 {
		t.Errorf("handled %d, %d left", n.Load(), q.Len())
	}
}

func TestMemoryFull(t *testing.T) {
	q := NewMemory(1)
	if err := q.Enqueue(context.Background(), job("1")); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(context.Background(), job("2")); !errors.Is(err, ErrFull) {
		t.Errorf("err = %v, want ErrFull", err)
	}
}

type fakeSQS struct {
	sent    []string
	inbox   []types.Message
	deleted []string
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.sent = append(f.sent, aws.ToString(in.MessageBody))
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	out := &sqs.ReceiveMessageOutput{Messages: f.inbox}
	f.inbox = nil
	return out, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	return &sqs.DeleteMessageOutput{}, nil
}

func TestSQSRoundTrip(t *testing.T) {
	f := &fakeSQS{}
	q := NewSQS(f, "https://sqs.example/q")
	ctx := context.Background()

	if err := q.Enqueue(ctx, job("wamid.1")); err != nil {
		t.Fatal(err)
	}
	f.inbox = []types.Message{
		{Body: aws.String(f.sent[0]), ReceiptHandle: aws.String("r1")},
		{Body: aws.String("not json"), ReceiptHandle: aws.String("r2"), MessageId: aws.String("bad")},
	}

	got, err := q.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Job.Message.ID != "wamid.1" || got[0].Job.PhoneNumberID != "pn" {
		t.Fatalf("received %+v", got)
	}
	// The unreadable message was deleted straight away.
	if len(f.deleted) != 1 || f.deleted[0] != "r2" {
		t.Errorf("deleted = %v", f.deleted)
	}
	if err := got[0].Ack(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) != 2 || f.deleted[1] != "r1" {
		t.Errorf("deleted = %v", f.deleted)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := q.Receive(cancelled); !errors.Is(err, ErrClosed) {
		t.Errorf("Receive after shutdown: %v, want ErrClosed", err)
	}
}
