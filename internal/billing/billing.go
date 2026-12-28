// Package billing charges school parents a subscription to use the
// WhatsApp assistant: a free trial, then a paid period bought through a
// Paystack payment link. Staff and other users are never charged.
package billing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"opk-whatsapp-ai/internal/paystack"
	"opk-whatsapp-ai/internal/phone"
	"opk-whatsapp-ai/internal/users"
)

// Plan is something a parent can buy.
type Plan struct {
	ID     string
	Label  string // e.g. "1 month"
	Amount int64  // smallest currency unit (pesewas)
	Days   int
}

// Config is one organization's subscription settings.
type Config struct {
	OrgID   string
	OrgName string
	// FreeDays is the free trial, counted from the family's first message.
	FreeDays int
	Currency string
	Plans    []Plan
	// MonthlyLimit caps a phone's answered questions per calendar month;
	// 0 means no limit.
	MonthlyLimit int
	// EmailDomain builds the receipt address Paystack requires (parents
	// give no email): p<hash of phone>@EmailDomain.
	EmailDomain string
	Location    *time.Location
}

// Payments is the payment provider (Paystack).
type Payments interface {
	Initialize(ctx context.Context, co paystack.Checkout) (string, error)
	Verify(ctx context.Context, reference string) (paystack.Transaction, error)
}

// Service decides whether a parent may ask a question, and completes
// payments.
type Service struct {
	cfg   Config
	store *Store
	pay   Payments
	now   func() time.Time

	mu       sync.Mutex
	reminded map[string]string // phone -> date of the last reminder
}

// remindBefore is how long before the end of a period parents are told.
const remindBefore = 3 * 24 * time.Hour

// linkReuse is how long an unpaid payment link is offered again instead
// of creating a new one.
const linkReuse = time.Hour

// reconcileWindow is how far back unpaid links are checked with Paystack
// when a parent without access writes (in case a webhook was missed).
const reconcileWindow = 48 * time.Hour

// New creates the service for one organization.
func New(cfg Config, store *Store, pay Payments) *Service {
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	return &Service{cfg: cfg, store: store, pay: pay, now: time.Now, reminded: map[string]string{}}
}

// Decision is the result of Gate.
type Decision struct {
	// Allowed means answer the question.
	Allowed bool
	// Reply is sent instead of an answer when not allowed.
	Reply string
	// Reason says why not allowed: ReasonPaywall, ReasonLimit or
	// ReasonNoLink (no payment link could be created).
	Reason string
	// Note is added after the answer when allowed (welcome, reminder or
	// payment received); often empty.
	Note string
}

// Reasons a parent is not allowed.
const (
	ReasonPaywall = "paywall"
	ReasonLimit   = "limit"
	ReasonNoLink  = "no_link"
)

// Charged reports whether u pays for the service: school parents only.
func Charged(u *users.User) bool {
	return u != nil && u.Kind == users.KindParent && len(u.StudentIDs) > 0
}

func subjectsOf(u *users.User) []string {
	ids := append([]int64(nil), u.StudentIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "student:" + strconv.FormatInt(id, 10)
	}
	return out
}

// Gate decides whether u, writing from number, may ask a question.
func (s *Service) Gate(ctx context.Context, number string, u *users.User) (Decision, error) {
	if !Charged(u) {
		return Decision{Allowed: true}, nil
	}
	now := s.now()
	subjects := subjectsOf(u)

	acc, err := s.store.Access(ctx, s.cfg.OrgID, subjects, now)
	if err != nil {
		return Decision{}, fmt.Errorf("read subscription: %w", err)
	}

	note := ""
	if !s.active(acc, now) {
		// A payment may have succeeded without its webhook reaching us.
		paidUntil, ok := s.reconcile(ctx, number)
		if !ok {
			reply, ok := s.paywall(ctx, number, subjects, acc, now)
			reason := ReasonPaywall
			if !ok {
				reason = ReasonNoLink
			}
			return Decision{Reply: reply, Reason: reason}, nil
		}
		acc.PaidUntil = paidUntil
		note = s.paidNote(paidUntil)
	}

	if s.cfg.MonthlyLimit > 0 {
		used, err := s.store.Usage(ctx, s.cfg.OrgID, number, s.month(now))
		if err != nil {
			return Decision{}, fmt.Errorf("read usage: %w", err)
		}
		if used >= s.cfg.MonthlyLimit {
			return Decision{Reply: s.limitReply(now), Reason: ReasonLimit}, nil
		}
	}

	if note == "" {
		note = s.note(number, acc, now)
	}
	return Decision{Allowed: true, Note: note}, nil
}

// Answered counts an answered question toward the monthly limit.
func (s *Service) Answered(ctx context.Context, number string, u *users.User) {
	if !Charged(u) || s.cfg.MonthlyLimit <= 0 {
		return
	}
	if err := s.store.AddUsage(ctx, s.cfg.OrgID, number, s.month(s.now())); err != nil {
		log.Printf("billing[%s]: count usage for %s: %v", s.cfg.OrgID, phone.Mask(number), err)
	}
}

func (s *Service) trialEnd(acc Access) time.Time {
	return acc.TrialStart.AddDate(0, 0, s.cfg.FreeDays)
}

func (s *Service) active(acc Access, now time.Time) bool {
	return now.Before(s.trialEnd(acc)) || now.Before(acc.PaidUntil)
}

func (s *Service) month(t time.Time) string { return t.In(s.cfg.Location).Format("2006-01") }

func (s *Service) date(t time.Time) string { return t.In(s.cfg.Location).Format("2 Jan 2006") }

// Money formats an amount in the smallest unit, e.g. "GHS 10" or
// "GHS 10.50".
func (s *Service) money(amount int64) string {
	if amount%100 == 0 {
		return fmt.Sprintf("%s %d", s.cfg.Currency, amount/100)
	}
	return fmt.Sprintf("%s %d.%02d", s.cfg.Currency, amount/100, amount%100)
}

// note is the line added after an answer: a welcome on the first message,
// or, at most once a day, a reminder that access ends soon.
func (s *Service) note(number string, acc Access, now time.Time) string {
	trialEnd := s.trialEnd(acc)
	if acc.Started {
		s.markReminded(number, now)
		return fmt.Sprintf("Welcome! Your first %d days are free, until %s. After that it's %s.",
			s.cfg.FreeDays, s.date(trialEnd), s.priceList())
	}

	end, paid := trialEnd, false
	if acc.PaidUntil.After(end) {
		end, paid = acc.PaidUntil, true
	}
	if end.Sub(now) > remindBefore || !s.markReminded(number, now) {
		return ""
	}
	if paid {
		return fmt.Sprintf("Reminder: your subscription ends on %s. You can renew then for %s.", s.date(end), s.priceList())
	}
	return fmt.Sprintf("Reminder: your free period ends on %s. After that it's %s.", s.date(end), s.priceList())
}

// markReminded records a reminder for today and reports whether none had
// been sent today.
func (s *Service) markReminded(number string, now time.Time) bool {
	day := now.In(s.cfg.Location).Format("2006-01-02")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reminded[number] == day {
		return false
	}
	if len(s.reminded) > 10000 {
		s.reminded = map[string]string{}
	}
	s.reminded[number] = day
	return true
}

func (s *Service) priceList() string {
	parts := make([]string, len(s.cfg.Plans))
	for i, p := range s.cfg.Plans {
		parts[i] = s.money(p.Amount) + " for " + p.Label
	}
	return strings.Join(parts, " or ")
}

func (s *Service) limitReply(now time.Time) string {
	local := now.In(s.cfg.Location)
	next := time.Date(local.Year(), local.Month()+1, 1, 0, 0, 0, 0, s.cfg.Location)
	return fmt.Sprintf("You've reached this month's limit of %d questions. It resets on %s.",
		s.cfg.MonthlyLimit, s.date(next))
}

func (s *Service) paidNote(until time.Time) string {
	return fmt.Sprintf("Thank you, your payment was received. Your subscription is active until %s.", s.date(until))
}

// paywall is the reply to a parent without access: payment links for
// each plan. ok is false when no link could be created.
func (s *Service) paywall(ctx context.Context, number string, subjects []string, acc Access, now time.Time) (string, bool) {
	var b strings.Builder
	if acc.PaidUntil.IsZero() {
		fmt.Fprintf(&b, "Your free period with the %s assistant ended on %s.", s.cfg.OrgName, s.date(s.trialEnd(acc)))
	} else {
		fmt.Fprintf(&b, "Your %s assistant subscription ended on %s.", s.cfg.OrgName, s.date(acc.PaidUntil))
	}
	b.WriteString(" To keep using it, please subscribe:\n")

	links := 0
	for _, p := range s.cfg.Plans {
		url, err := s.link(ctx, number, subjects, p, now)
		if err != nil {
			log.Printf("billing[%s]: payment link for %s (%s): %v", s.cfg.OrgID, phone.Mask(number), p.ID, err)
			continue
		}
		fmt.Fprintf(&b, "\n• %s for %s:\n%s\n", s.money(p.Amount), p.Label, url)
		links++
	}
	if links == 0 {
		return fmt.Sprintf("Your access to the %s assistant has ended, and I couldn't create a payment link right now. Please try again in a little while.", s.cfg.OrgName), false
	}
	b.WriteString("\nPay with Mobile Money or card. One payment covers your whole family. Once you've paid, send any message to continue.")
	return b.String(), true
}

// link returns a payment page for the plan, reusing a recent unpaid one.
func (s *Service) link(ctx context.Context, number string, subjects []string, p Plan, now time.Time) (string, error) {
	pending, err := s.store.Pending(ctx, s.cfg.OrgID, number, now.Add(-linkReuse))
	if err != nil {
		return "", err
	}
	key := strings.Join(subjects, ",")
	for _, old := range pending {
		if old.Plan == p.ID && old.Amount == p.Amount && strings.Join(old.Subjects, ",") == key {
			return old.URL, nil
		}
	}

	ref, err := newReference(s.cfg.OrgID)
	if err != nil {
		return "", err
	}
	url, err := s.pay.Initialize(ctx, paystack.Checkout{
		Email:     s.email(number),
		Amount:    p.Amount,
		Currency:  s.cfg.Currency,
		Reference: ref,
		Metadata:  map[string]string{"org": s.cfg.OrgID, "plan": p.ID, "phone": number},
	})
	if err != nil {
		return "", err
	}
	err = s.store.AddPayment(ctx, Payment{
		Reference: ref, Org: s.cfg.OrgID, Phone: number, Plan: p.ID,
		Amount: p.Amount, Currency: s.cfg.Currency, Days: p.Days,
		Subjects: subjects, URL: url, Created: now,
	})
	if err != nil {
		return "", err
	}
	return url, nil
}

// email is the receipt address Paystack requires. It is derived from the
// phone number without revealing it.
func (s *Service) email(number string) string {
	sum := sha256.Sum256([]byte(s.cfg.OrgID + ":" + number))
	return "p" + hex.EncodeToString(sum[:8]) + "@" + s.cfg.EmailDomain
}

func newReference(org string) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return org + "-" + hex.EncodeToString(b), nil
}

// reconcile asks Paystack about the phone's recent unpaid links and
// completes any that were paid. It returns the new end of the paid period.
func (s *Service) reconcile(ctx context.Context, number string) (time.Time, bool) {
	pending, err := s.store.Pending(ctx, s.cfg.OrgID, number, s.now().Add(-reconcileWindow))
	if err != nil {
		log.Printf("billing[%s]: read pending payments: %v", s.cfg.OrgID, err)
		return time.Time{}, false
	}
	var (
		until time.Time
		ok    bool
	)
	for _, p := range pending {
		u, done, err := s.complete(ctx, p)
		if err != nil {
			log.Printf("billing[%s]: check payment %s: %v", s.cfg.OrgID, p.Reference, err)
			continue
		}
		if done {
			until, ok = u, true
		}
	}
	return until, ok
}

// ErrUnknownPayment means the reference is not one of this
// organization's payments.
var ErrUnknownPayment = errors.New("unknown payment")

// Confirm completes a payment Paystack reported as successful. It returns
// the phone to thank and the message, or an empty phone when there is
// nothing to say (already completed, not paid, or the amount is wrong).
// An error other than ErrUnknownPayment means try again later.
func (s *Service) Confirm(ctx context.Context, reference string) (string, string, error) {
	p, err := s.store.Payment(ctx, reference)
	if err != nil {
		return "", "", err
	}
	if p == nil || p.Org != s.cfg.OrgID {
		return "", "", ErrUnknownPayment
	}
	if p.Status != statusPending {
		return "", "", nil
	}
	until, done, err := s.complete(ctx, p)
	if err != nil || !done {
		return "", "", err
	}
	return p.Phone, s.paidNote(until), nil
}

// complete checks the payment with Paystack and, if it was paid in full,
// extends the family's subscription.
func (s *Service) complete(ctx context.Context, p *Payment) (time.Time, bool, error) {
	t, err := s.pay.Verify(ctx, p.Reference)
	if err != nil {
		return time.Time{}, false, err
	}
	if !t.Paid() {
		return time.Time{}, false, nil
	}
	if t.Amount != p.Amount || !strings.EqualFold(t.Currency, p.Currency) {
		log.Printf("billing[%s]: payment %s paid %d %s, expected %d %s; not applied",
			s.cfg.OrgID, p.Reference, t.Amount, t.Currency, p.Amount, p.Currency)
		return time.Time{}, false, nil
	}
	until, done, err := s.store.Complete(ctx, p.Reference, s.now(), s.cfg.FreeDays)
	if err != nil {
		return time.Time{}, false, err
	}
	if done {
		log.Printf("billing[%s]: payment %s (%s) received from %s; paid until %s",
			s.cfg.OrgID, p.Reference, p.Plan, phone.Mask(p.Phone), s.date(until))
	}
	return until, done, nil
}

// ToMinor converts an amount in major units (10.5) to the smallest unit
// (1050).
func ToMinor(amount float64) int64 { return int64(math.Round(amount * 100)) }
