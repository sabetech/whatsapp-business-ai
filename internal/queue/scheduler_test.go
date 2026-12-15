package queue

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/dedupe"
	"opk-whatsapp-ai/internal/whatsapp"
)

func orgJob(pn, id string) Job {
	return Job{PhoneNumberID: pn, Message: whatsapp.Message{ID: id, From: "233241234567", Type: "text"}}
}

// A slow organization must not hold every worker: while its jobs are
// stuck, another organization's jobs are still answered.
func TestConsumeSlowOrgDoesNotBlockOthers(t *testing.T) {
	q := NewMemory(100)
	for _, j := range []Job{
		orgJob("slow", "s1"), orgJob("slow", "s2"), orgJob("slow", "s3"), orgJob("slow", "s4"),
		orgJob("fast", "f1"), orgJob("fast", "f2"),
	} {
		if err := q.Enqueue(context.Background(), j); err != nil {
			t.Fatal(err)
		}
	}

	release := make(chan struct{})
	fastDone := make(chan string, 2)
	var slowRunning, slowMax atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Consume(ctx, q, dedupe.NewMemory(), ConsumerOptions{Workers: 4, Lease: time.Minute, PerOrgLimit: 2},
			func(_ context.Context, j Job) {
				if j.PhoneNumberID == "fast" {
					fastDone <- j.Message.ID
					return
				}
				n := slowRunning.Add(1)
				for {
					m := slowMax.Load()
					if n <= m || slowMax.CompareAndSwap(m, n) {
						break
					}
				}
				<-release
				slowRunning.Add(-1)
			})
	}()

	for range 2 {
		select {
		case <-fastDone:
		case <-time.After(5 * time.Second):
			t.Fatal("the fast organization's jobs waited behind the slow one")
		}
	}
	if got := slowMax.Load(); got != 2 {
		t.Errorf("slow organization ran %d jobs at once, want its limit of 2", got)
	}

	close(release)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Consume did not finish the waiting jobs")
	}
	if got := slowMax.Load(); got > 2 {
		t.Errorf("slow organization ran %d jobs at once, limit 2", got)
	}
}

// Workers rotate between organizations instead of emptying one first.
func TestSchedulerRotatesBetweenOrgs(t *testing.T) {
	s := newScheduler(10, 100)
	for _, j := range []Job{orgJob("a", "a1"), orgJob("a", "a2"), orgJob("a", "a3"), orgJob("b", "b1"), orgJob("c", "c1"), orgJob("b", "b2")} {
		s.add(NewDelivery(j, nil))
	}
	s.close()

	var got []string
	for {
		d, ok := s.take()
		if !ok {
			break
		}
		got = append(got, d.Job.Message.ID)
		s.finish(d)
	}
	want := []string{"a1", "b1", "c1", "a2", "b2", "a3"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
}

// add blocks once maxPending jobs are waiting, and resumes as they start.
func TestSchedulerBoundsWaitingJobs(t *testing.T) {
	s := newScheduler(1, 2)
	s.add(NewDelivery(orgJob("a", "1"), nil))
	s.add(NewDelivery(orgJob("a", "2"), nil))

	var wg sync.WaitGroup
	added := make(chan struct{})
	wg.Go(func() {
		s.add(NewDelivery(orgJob("a", "3"), nil))
		close(added)
	})
	select {
	case <-added:
		t.Fatal("add did not wait while the scheduler was full")
	case <-time.After(50 * time.Millisecond):
	}

	d, _ := s.take()
	select {
	case <-added:
	case <-time.After(5 * time.Second):
		t.Fatal("add did not resume after a job started")
	}
	s.finish(d)
	wg.Wait()
}
