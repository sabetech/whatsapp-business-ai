package queue

import "sync"

// scheduler holds received jobs until a worker can run them, so that no
// organization runs more than limit jobs at once. Jobs of an organization
// at its limit wait here without holding a worker; workers take the next
// runnable job, rotating between organizations. Jobs are grouped by
// business number (Job.PhoneNumberID), which identifies the organization.
type scheduler struct {
	mu   sync.Mutex
	cond *sync.Cond

	limit      int // jobs per organization at once
	maxPending int // add blocks while this many jobs wait

	pending map[string][]Delivery
	running map[string]int
	keys    []string // organizations with waiting jobs, in rotation order
	next    int      // where the rotation resumes
	waiting int
	closed  bool
}

func newScheduler(limit, maxPending int) *scheduler {
	s := &scheduler{
		limit:      max(limit, 1),
		maxPending: max(maxPending, 1),
		pending:    map[string][]Delivery{},
		running:    map[string]int{},
	}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// add queues a delivery. It blocks while maxPending jobs are already
// waiting, which stops the consumer from receiving more.
func (s *scheduler) add(d Delivery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.waiting >= s.maxPending {
		s.cond.Wait()
	}
	key := d.Job.PhoneNumberID
	if len(s.pending[key]) == 0 {
		s.keys = append(s.keys, key)
	}
	s.pending[key] = append(s.pending[key], d)
	s.waiting++
	s.cond.Broadcast()
}

// close says no more jobs will be added; take returns false once every
// waiting job has been handed out.
func (s *scheduler) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cond.Broadcast()
}

// take waits for a job whose organization is under its limit and marks it
// running. Call finish when it is done.
func (s *scheduler) take() (Delivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if d, ok := s.pick(); ok {
			return d, true
		}
		if s.closed && s.waiting == 0 {
			return Delivery{}, false
		}
		s.cond.Wait()
	}
}

func (s *scheduler) pick() (Delivery, bool) {
	n := len(s.keys)
	for i := range n {
		idx := (s.next + i) % n
		key := s.keys[idx]
		if s.running[key] >= s.limit {
			continue
		}
		queue := s.pending[key]
		d := queue[0]
		queue[0] = Delivery{}
		queue = queue[1:]
		s.running[key]++
		s.waiting--
		if len(queue) == 0 {
			delete(s.pending, key)
			s.keys = append(s.keys[:idx], s.keys[idx+1:]...)
			s.next = idx // the following organization moved into idx
		} else {
			s.pending[key] = queue
			s.next = idx + 1
		}
		if len(s.keys) > 0 {
			s.next %= len(s.keys)
		} else {
			s.next = 0
		}
		s.cond.Broadcast() // room for add
		return d, true
	}
	return Delivery{}, false
}

// finish marks a job taken with take as done.
func (s *scheduler) finish(d Delivery) {
	s.mu.Lock()
	key := d.Job.PhoneNumberID
	if s.running[key]--; s.running[key] <= 0 {
		delete(s.running, key)
	}
	s.mu.Unlock()
	s.cond.Broadcast()
}
