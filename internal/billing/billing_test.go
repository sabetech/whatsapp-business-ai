package billing

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/paystack"
	"opk-whatsapp-ai/internal/users"
)

// fakePaystack records payment links and lets tests mark them paid.
type fakePaystack struct {
	mu       sync.Mutex
	inits    []paystack.Checkout
	paid     map[string]int64 // reference -> amount paid
	currency string
	failInit bool
}

func (f *fakePaystack) Initialize(_ context.Context, co paystack.Checkout) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failInit {
		return "", errors.New("paystack down")
	}
	f.inits = append(f.inits, co)
	return "https://pay.test/" + co.Reference, nil
}

func (f *fakePaystack) Verify(_ context.Context, ref string) (paystack.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	amount, ok := f.paid[ref]
	if !ok {
		return paystack.Transaction{Reference: ref, Status: "abandoned"}, nil
	}
	cur := f.currency
	if cur == "" {
		cur = "GHS"
	}
	return paystack.Transaction{Reference: ref, Status: "success", Amount: amount, Currency: cur}, nil
}

// pay marks the latest link for plan as paid in full and returns its
// reference.
func (f *fakePaystack) pay(t *testing.T, plan string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.inits) - 1; i >= 0; i-- {
		if f.inits[i].Metadata["plan"] == plan {
			if f.paid == nil {
				f.paid = map[string]int64{}
			}
			f.paid[f.inits[i].Reference] = f.inits[i].Amount
			return f.inits[i].Reference
		}
	}
	t.Fatalf("no payment link for plan %s", plan)
	return ""
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func (c *clock) days(n int)              { c.advance(time.Duration(n) * 24 * time.Hour) }
func parent(n string, ids ...int64) *users.User {
	return &users.User{ID: "parent:" + n, Role: "parent", Kind: users.KindParent, StudentIDs: ids}
}

func newTestService(t *testing.T, limit int) (*Service, *fakePaystack, *clock) {
	t.Helper()
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	pay := &fakePaystack{}
	c := &clock{t: time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)}
	s := New(Config{
		OrgID: "school", OrgName: "The School", FreeDays: 30, Currency: "GHS",
		Plans: []Plan{
			{ID: "month", Label: "1 month", Amount: 1000, Days: 30},
			{ID: "term", Label: "1 term (3 months)", Amount: 2500, Days: 91},
		},
		MonthlyLimit: limit, EmailDomain: "example.com", Location: time.UTC,
	}, store, pay)
	s.now = c.now
	return s, pay, c
}

func gate(t *testing.T, s *Service, number string, u *users.User) Decision {
	t.Helper()
	d, err := s.Gate(context.Background(), number, u)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFreeTrialThenPaywall(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	mum := parent("233200000001", 1, 2)

	d := gate(t, s, "233200000001", mum)
	if !d.Allowed || !strings.Contains(d.Note, "Welcome") || !strings.Contains(d.Note, "3 Feb 2027") {
		t.Fatalf("first message: %+v", d)
	}
	if d := gate(t, s, "233200000001", mum); !d.Allowed || d.Note != "" {
		t.Fatalf("second message should be plain: %+v", d)
	}

	c.days(29)
	if d := gate(t, s, "233200000001", mum); !d.Allowed {
		t.Fatalf("day 29 should still be free: %+v", d)
	}

	c.days(2)
	d = gate(t, s, "233200000001", mum)
	if d.Allowed {
		t.Fatal("trial should have ended")
	}
	for _, want := range []string{"free period", "GHS 10 for 1 month", "GHS 25 for 1 term", "https://pay.test/school-", "whole family"} {
		if !strings.Contains(d.Reply, want) {
			t.Errorf("paywall missing %q:\n%s", want, d.Reply)
		}
	}
	if len(pay.inits) != 2 {
		t.Fatalf("want 2 payment links, got %d", len(pay.inits))
	}
	co := pay.inits[0]
	if co.Amount != 1000 || co.Currency != "GHS" || strings.Contains(co.Email, "233200000001") || !strings.HasSuffix(co.Email, "@example.com") {
		t.Errorf("checkout = %+v", co)
	}

	// Asking again soon reuses the same links.
	gate(t, s, "233200000001", mum)
	if len(pay.inits) != 2 {
		t.Fatalf("links should be reused, got %d", len(pay.inits))
	}
}

func TestPaymentCoversTheFamily(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	mum := parent("233200000001", 1, 2)
	dad := parent("233200000002", 2)

	gate(t, s, "233200000001", mum)
	c.days(31)
	if d := gate(t, s, "233200000002", dad); d.Allowed {
		t.Fatal("dad shares the family's trial, which has ended")
	}
	gate(t, s, "233200000001", mum)
	ref := pay.pay(t, "month")

	number, msg, err := s.Confirm(context.Background(), ref)
	if err != nil || number != "233200000001" || !strings.Contains(msg, "active until 6 Mar 2027") {
		t.Fatalf("Confirm = %q, %q, %v", number, msg, err)
	}
	if d := gate(t, s, "233200000002", dad); !d.Allowed {
		t.Fatalf("dad should be covered by mum's payment: %+v", d)
	}

	// Paystack sends the same webhook again: nothing more happens.
	if number, _, err := s.Confirm(context.Background(), ref); err != nil || number != "" {
		t.Fatalf("second Confirm = %q, %v", number, err)
	}
	if _, _, err := s.Confirm(context.Background(), "someone-else"); !errors.Is(err, ErrUnknownPayment) {
		t.Fatalf("unknown reference: %v", err)
	}

	c.days(30)
	if d := gate(t, s, "233200000001", mum); d.Allowed || !strings.Contains(d.Reply, "subscription ended on 6 Mar 2027") {
		t.Fatalf("paid period should have ended: %+v", d)
	}
}

func TestPaymentWithoutWebhookIsFound(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	mum := parent("233200000001", 1)
	gate(t, s, "233200000001", mum)
	c.days(31)
	gate(t, s, "233200000001", mum)
	pay.pay(t, "term")

	c.advance(5 * time.Minute)
	d := gate(t, s, "233200000001", mum)
	if !d.Allowed || !strings.Contains(d.Note, "payment was received") {
		t.Fatalf("paid parent should get in: %+v", d)
	}
}

func TestWrongAmountIsNotApplied(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	mum := parent("233200000001", 1)
	gate(t, s, "233200000001", mum)
	c.days(31)
	gate(t, s, "233200000001", mum)
	ref := pay.pay(t, "month")
	pay.paid[ref] = 100 // paid GHS 1 instead of 10

	if number, _, err := s.Confirm(context.Background(), ref); err != nil || number != "" {
		t.Fatalf("Confirm = %q, %v", number, err)
	}
	if d := gate(t, s, "233200000001", mum); d.Allowed {
		t.Fatal("an underpayment must not unlock")
	}
}

func TestPayingDuringTrialStartsAfterIt(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	day0 := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	subjects := []string{"student:1"}
	if _, err := store.Access(ctx, "school", subjects, day0); err != nil {
		t.Fatal(err)
	}
	add := func(ref string) {
		err := store.AddPayment(ctx, Payment{Reference: ref, Org: "school", Phone: "233200000001",
			Plan: "month", Amount: 1000, Currency: "GHS", Days: 30, Subjects: subjects, URL: "u", Created: day0})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Paid on day 5 of a 30-day trial: the paid month starts when the
	// trial ends (3 Feb).
	add("r1")
	until, done, err := store.Complete(ctx, "r1", day0.AddDate(0, 0, 5), 30)
	if err != nil || !done || !until.Equal(time.Date(2027, 3, 5, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("first payment: %v %v %v", until, done, err)
	}
	// A second payment adds another month after the first.
	add("r2")
	until, _, _ = store.Complete(ctx, "r2", day0.AddDate(0, 0, 10), 30)
	if !until.Equal(time.Date(2027, 4, 4, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("second payment: %v", until)
	}
	if _, done, _ := store.Complete(ctx, "r2", day0.AddDate(0, 0, 11), 30); done {
		t.Fatal("a payment completes once")
	}
}

func TestNewChildJoinsFamilyTrial(t *testing.T) {
	s, _, c := newTestService(t, 0)
	gate(t, s, "233200000001", parent("233200000001", 1))
	c.days(31)
	// A second child is enrolled: the family's trial is not restarted.
	if d := gate(t, s, "233200000001", parent("233200000001", 1, 3)); d.Allowed {
		t.Fatal("a new child must not restart the trial")
	}
}

func TestMonthlyLimit(t *testing.T) {
	s, _, c := newTestService(t, 2)
	mum := parent("233200000001", 1)
	for i := 0; i < 2; i++ {
		if d := gate(t, s, "233200000001", mum); !d.Allowed {
			t.Fatalf("question %d: %+v", i+1, d)
		}
		s.Answered(context.Background(), "233200000001", mum)
	}
	d := gate(t, s, "233200000001", mum)
	if d.Allowed || !strings.Contains(d.Reply, "limit of 2") || !strings.Contains(d.Reply, "1 Feb 2027") {
		t.Fatalf("over limit: %+v", d)
	}
	c.days(28) // February
	if d := gate(t, s, "233200000001", mum); !d.Allowed {
		t.Fatalf("limit should reset in a new month: %+v", d)
	}
}

func TestReminderOncePerDay(t *testing.T) {
	s, _, c := newTestService(t, 0)
	mum := parent("233200000001", 1)
	gate(t, s, "233200000001", mum)
	c.days(28)
	d := gate(t, s, "233200000001", mum)
	if !strings.Contains(d.Note, "free period ends on 3 Feb 2027") {
		t.Fatalf("want reminder, got %+v", d)
	}
	if d := gate(t, s, "233200000001", mum); d.Note != "" {
		t.Fatalf("reminder twice in a day: %q", d.Note)
	}
	c.days(1)
	if d := gate(t, s, "233200000001", mum); d.Note == "" {
		t.Fatal("want a reminder the next day")
	}
}

func TestStaffAreFree(t *testing.T) {
	s, pay, c := newTestService(t, 1)
	staff := &users.User{ID: "staff:1", Role: "Admin", Kind: users.KindStaff}
	c.days(400)
	for i := 0; i < 3; i++ {
		d := gate(t, s, "233200000009", staff)
		if !d.Allowed || d.Note != "" {
			t.Fatalf("staff: %+v", d)
		}
		s.Answered(context.Background(), "233200000009", staff)
	}
	if len(pay.inits) != 0 {
		t.Fatal("staff must never get payment links")
	}
}

func TestPaystackDown(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	mum := parent("233200000001", 1)
	gate(t, s, "233200000001", mum)
	c.days(31)
	pay.failInit = true
	d := gate(t, s, "233200000001", mum)
	if d.Allowed || !strings.Contains(d.Reply, "couldn't create a payment link") {
		t.Fatalf("%+v", d)
	}
}

func TestStoreSurvivesReopen(t *testing.T) {
	path := t.TempDir() + "/billing.db"
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	if _, err := store.Access(context.Background(), "school", []string{"student:1"}, now); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	acc, err := store.Access(context.Background(), "school", []string{"student:1"}, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if acc.Started || !acc.TrialStart.Equal(now) {
		t.Fatalf("trial not kept: %+v", acc)
	}
}

func TestMoney(t *testing.T) {
	s, _, _ := newTestService(t, 0)
	for amount, want := range map[int64]string{1000: "GHS 10", 1050: "GHS 10.50", 5: "GHS 0.05"} {
		if got := s.money(amount); got != want {
			t.Errorf("money(%d) = %q, want %q", amount, got, want)
		}
	}
	if ToMinor(10.5) != 1050 || ToMinor(0.1+0.2) != 30 {
		t.Error("ToMinor rounding")
	}
}

func TestStats(t *testing.T) {
	s, pay, c := newTestService(t, 0)
	gate(t, s, "233200000001", parent("233200000001", 1, 2))
	gate(t, s, "233200000003", parent("233200000003", 3))
	c.days(31)
	gate(t, s, "233200000001", parent("233200000001", 1, 2))
	ref := pay.pay(t, "month")
	if _, _, err := s.Confirm(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	gate(t, s, "233200000004", parent("233200000004", 4)) // new family, in trial

	stats, err := s.store.Stats(context.Background(), c.t.Add(-time.Hour), c.t, map[string]int{"school": 30})
	if err != nil || len(stats) != 1 {
		t.Fatalf("%v %+v", err, stats)
	}
	st := stats[0]
	if st.Payments != 1 || st.Revenue["GHS"] != 1000 || st.PaidStudents != 2 || st.TrialStudents != 1 || st.PendingLinks != 1 {
		t.Fatalf("stats = %+v", st)
	}
}
