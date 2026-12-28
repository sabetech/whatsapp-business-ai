// Package monitor records what happens to every message (answered,
// refused, failed, how long it took and what the model cost) and to each
// organization's data source, and summarizes it for the admin dashboard.
//
// No message text is stored, and phone numbers are kept masked.
package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Outcomes. Each has a level (see Level).
const (
	// ok
	Answered        = "answered"
	Reset           = "reset"
	PaymentReceived = "payment_received"

	// denied: the service worked and said no
	NotRegistered = "not_registered"
	NotPermitted  = "not_permitted"
	TextOnly      = "text_only"
	TooLong       = "too_long"
	Paywall       = "paywall"
	Limit         = "limit"
	UnknownNumber = "unknown_number"
	BadRequest    = "bad_request"

	// failed: something is broken
	AgentFailed    = "agent_failed"
	LookupFailed   = "lookup_failed"
	Unavailable    = "source_unavailable"
	SendFailed     = "send_failed"
	BillingFailed  = "billing_failed"
	Busy           = "busy"
	EnqueueFailed  = "enqueue_failed"
	PaymentFailed  = "payment_failed"
	LinkFailed     = "link_failed"
	WebhookRefused = "webhook_rejected"
)

// Levels of outcome.
const (
	LevelOK     = "ok"
	LevelDenied = "denied"
	LevelFailed = "failed"
)

// Level classifies an outcome. Webhooks with a bad signature and messages
// to an unconfigured business number count as failures: they usually mean
// a configuration mistake.
func Level(outcome string) string {
	switch outcome {
	case Answered, Reset, PaymentReceived:
		return LevelOK
	case NotRegistered, NotPermitted, TextOnly, TooLong, Paywall, Limit, BadRequest:
		return LevelDenied
	default:
		return LevelFailed
	}
}

// Event is one handled message or webhook.
type Event struct {
	Time     time.Time
	Org      string // "" when unknown (e.g. a rejected webhook)
	Channel  string // whatsapp, api, paystack
	Outcome  string
	Role     string
	User     string // masked phone number or caller ID
	Duration time.Duration

	LLMCalls         int
	LLMFailed        int
	PromptTokens     int
	CompletionTokens int
	Cost             float64

	Error string
}

// Monitor stores events in SQLite.
type Monitor struct {
	db      *sql.DB
	started time.Time
	now     func() time.Time
	// Persistent is false when events are kept in memory only.
	Persistent bool
}

// Retention is how long events are kept.
const Retention = 90 * 24 * time.Hour

// Open opens (creating if needed) the SQLite file at path. If it cannot be
// opened, events are kept in memory instead, so monitoring never stops the
// service.
func Open(path string) *Monitor {
	m, err := open(path)
	if err == nil {
		m.Persistent = path != ":memory:"
		return m
	}
	log.Printf("Monitoring: cannot open %s (%v); keeping events in memory until restart", path, err)
	m, err = open(":memory:")
	if err != nil {
		log.Fatalf("Monitoring: %v", err)
	}
	return m
}

func open(path string) (*Monitor, error) {
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS events (
			id                INTEGER PRIMARY KEY,
			ts                INTEGER NOT NULL,
			org               TEXT NOT NULL,
			channel           TEXT NOT NULL,
			outcome           TEXT NOT NULL,
			level             TEXT NOT NULL,
			role              TEXT NOT NULL,
			user              TEXT NOT NULL,
			duration_ms       INTEGER NOT NULL,
			llm_calls         INTEGER NOT NULL,
			llm_failed        INTEGER NOT NULL,
			prompt_tokens     INTEGER NOT NULL,
			completion_tokens INTEGER NOT NULL,
			cost              REAL NOT NULL,
			error             TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS events_ts ON events (ts);
		CREATE TABLE IF NOT EXISTS org_events (
			id    INTEGER PRIMARY KEY,
			ts    INTEGER NOT NULL,
			org   TEXT NOT NULL,
			up    INTEGER NOT NULL,
			error TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS org_events_ts ON org_events (ts);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Monitor{db: db, started: time.Now(), now: time.Now}, nil
}

func (m *Monitor) Close() error { return m.db.Close() }

// Started is when the service started.
func (m *Monitor) Started() time.Time { return m.started }

const maxError = 500

// Record stores an event. It never fails the caller: problems are logged.
// A nil Monitor records nothing.
func (m *Monitor) Record(e Event) {
	if m == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = m.now()
	}
	if len(e.Error) > maxError {
		e.Error = e.Error[:maxError] + "…"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := m.db.ExecContext(ctx, `
		INSERT INTO events (ts, org, channel, outcome, level, role, user, duration_ms,
			llm_calls, llm_failed, prompt_tokens, completion_tokens, cost, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Time.UnixMilli(), e.Org, e.Channel, e.Outcome, Level(e.Outcome), e.Role, e.User,
		e.Duration.Milliseconds(), e.LLMCalls, e.LLMFailed, e.PromptTokens, e.CompletionTokens, e.Cost, e.Error)
	if err != nil {
		log.Printf("Monitoring: record event: %v", err)
	}
}

// OrgChanged records an organization's data source going down or coming
// back.
func (m *Monitor) OrgChanged(org string, up bool, cause error) {
	if m == nil {
		return
	}
	msg := ""
	if cause != nil {
		msg = cause.Error()
		if len(msg) > maxError {
			msg = msg[:maxError] + "…"
		}
	}
	upInt := 0
	if up {
		upInt = 1
	}
	if _, err := m.db.Exec(`INSERT INTO org_events (ts, org, up, error) VALUES (?, ?, ?, ?)`,
		m.now().UnixMilli(), org, upInt, msg); err != nil {
		log.Printf("Monitoring: record organization status: %v", err)
	}
}

// Run deletes events older than Retention once a day until ctx is done.
func (m *Monitor) Run(ctx context.Context) {
	if m == nil {
		return
	}
	for {
		cutoff := m.now().Add(-Retention).UnixMilli()
		if _, err := m.db.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, cutoff); err != nil && ctx.Err() == nil {
			log.Printf("Monitoring: delete old events: %v", err)
		}
		if _, err := m.db.ExecContext(ctx, `DELETE FROM org_events WHERE ts < ?`, cutoff); err != nil && ctx.Err() == nil {
			log.Printf("Monitoring: delete old events: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// Ranges the dashboard offers, with their chart bucket sizes.
var Ranges = map[string]struct{ Span, Bucket time.Duration }{
	"1h":  {time.Hour, 5 * time.Minute},
	"24h": {24 * time.Hour, time.Hour},
	"7d":  {7 * 24 * time.Hour, 6 * time.Hour},
	"30d": {30 * 24 * time.Hour, 24 * time.Hour},
}

// Totals add up events.
type Totals struct {
	Messages         int     `json:"messages"`
	Answered         int     `json:"answered"`
	Denied           int     `json:"denied"`
	Failed           int     `json:"failed"`
	FailureRate      float64 `json:"failure_rate"`
	P50ms            int64   `json:"p50_ms"`
	P95ms            int64   `json:"p95_ms"`
	Users            int     `json:"users"`
	LLMCalls         int     `json:"llm_calls"`
	LLMFailed        int     `json:"llm_failed"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
	LastMessage      int64   `json:"last_message,omitempty"` // unix ms
	LastFailure      int64   `json:"last_failure,omitempty"`
}

// Bucket is one bar of the activity chart.
type Bucket struct {
	Start    int64 `json:"t"` // unix ms
	Answered int   `json:"answered"`
	Denied   int   `json:"denied"`
	Failed   int   `json:"failed"`
}

// OutcomeCount counts one outcome.
type OutcomeCount struct {
	Org     string `json:"org"`
	Outcome string `json:"outcome"`
	Level   string `json:"level"`
	Count   int    `json:"count"`
}

// ErrorGroup is a recurring error.
type ErrorGroup struct {
	Org     string `json:"org"`
	Outcome string `json:"outcome"`
	Error   string `json:"error"`
	Count   int    `json:"count"`
	Last    int64  `json:"last"`
}

// EventView is an event as the dashboard shows it.
type EventView struct {
	Time       int64   `json:"t"`
	Org        string  `json:"org"`
	Channel    string  `json:"channel"`
	Outcome    string  `json:"outcome"`
	Level      string  `json:"level"`
	Role       string  `json:"role"`
	User       string  `json:"user"`
	DurationMS int64   `json:"duration_ms"`
	LLMCalls   int     `json:"llm_calls"`
	Cost       float64 `json:"cost"`
	Error      string  `json:"error"`
}

// OrgEvent is a data source going down or coming back.
type OrgEvent struct {
	Time  int64  `json:"t"`
	Org   string `json:"org"`
	Up    bool   `json:"up"`
	Error string `json:"error"`
}

// Summary is everything the dashboard shows for a time range.
type Summary struct {
	Range          string             `json:"range"`
	Since          int64              `json:"since"`
	BucketMS       int64              `json:"bucket_ms"`
	Totals         Totals             `json:"totals"`
	ByOrg          map[string]*Totals `json:"by_org"`
	Series         []Bucket           `json:"series"`
	Outcomes       []OutcomeCount     `json:"outcomes"`
	TopErrors      []ErrorGroup       `json:"top_errors"`
	RecentFailures []EventView        `json:"recent_failures"`
	Recent         []EventView        `json:"recent"`
	OrgEvents      []OrgEvent         `json:"org_events"`
}

// Summarize reports on events in the named range (see Ranges).
func (m *Monitor) Summarize(ctx context.Context, rangeName string) (*Summary, error) {
	r, ok := Ranges[rangeName]
	if !ok {
		return nil, fmt.Errorf("unknown range %q", rangeName)
	}
	now := m.now()
	since := now.Add(-r.Span)
	bucket := r.Bucket.Milliseconds()
	first := since.UnixMilli() / bucket * bucket

	s := &Summary{
		Range:    rangeName,
		Since:    since.UnixMilli(),
		BucketMS: bucket,
		ByOrg:    map[string]*Totals{},
	}
	for t := first; t <= now.UnixMilli(); t += bucket {
		s.Series = append(s.Series, Bucket{Start: t})
	}

	rows, err := m.db.QueryContext(ctx, `
		SELECT ts, org, channel, outcome, level, role, user, duration_ms, llm_calls, llm_failed,
		       prompt_tokens, completion_tokens, cost, error
		FROM events WHERE ts >= ? ORDER BY ts`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		durations = map[string][]int64{} // org ("" = all) -> answered durations
		users     = map[string]map[string]bool{}
		outcomes  = map[[2]string]int{}
		errs      = map[[3]string]*ErrorGroup{}
		events    []EventView
		failures  []EventView
	)
	add := func(t *Totals, e EventView, llmFailed, prompt, completion int) {
		t.Messages++
		switch e.Level {
		case LevelOK:
			t.Answered++
		case LevelDenied:
			t.Denied++
		default:
			t.Failed++
			t.LastFailure = e.Time
		}
		t.LastMessage = e.Time
		t.LLMCalls += e.LLMCalls
		t.LLMFailed += llmFailed
		t.PromptTokens += prompt
		t.CompletionTokens += completion
		t.Cost += e.Cost
	}

	for rows.Next() {
		var (
			e                             EventView
			llmFailed, prompt, completion int
		)
		if err := rows.Scan(&e.Time, &e.Org, &e.Channel, &e.Outcome, &e.Level, &e.Role, &e.User,
			&e.DurationMS, &e.LLMCalls, &llmFailed, &prompt, &completion, &e.Cost, &e.Error); err != nil {
			return nil, err
		}
		org := e.Org
		if org == "" {
			org = "(unknown)"
		}
		if s.ByOrg[org] == nil {
			s.ByOrg[org] = &Totals{}
			users[org] = map[string]bool{}
		}
		add(&s.Totals, e, llmFailed, prompt, completion)
		add(s.ByOrg[org], e, llmFailed, prompt, completion)

		if e.User != "" {
			users[org][e.User] = true
			if users[""] == nil {
				users[""] = map[string]bool{}
			}
			users[""][org+"\x00"+e.User] = true
		}
		if e.Outcome == Answered {
			durations[""] = append(durations[""], e.DurationMS)
			durations[org] = append(durations[org], e.DurationMS)
		}
		outcomes[[2]string{org, e.Outcome}]++

		if i := (e.Time/bucket*bucket - first) / bucket; i >= 0 && int(i) < len(s.Series) {
			b := &s.Series[i]
			switch e.Level {
			case LevelOK:
				b.Answered++
			case LevelDenied:
				b.Denied++
			default:
				b.Failed++
			}
		}

		if e.Level == LevelFailed {
			key := [3]string{org, e.Outcome, normalizeError(e.Error)}
			g := errs[key]
			if g == nil {
				g = &ErrorGroup{Org: org, Outcome: e.Outcome, Error: key[2]}
				errs[key] = g
			}
			g.Count++
			g.Last = e.Time
			failures = append(failures, e)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	finish := func(t *Totals, org string) {
		if t.Messages > 0 {
			t.FailureRate = float64(t.Failed) / float64(t.Messages)
		}
		t.P50ms, t.P95ms = percentile(durations[org], 0.5), percentile(durations[org], 0.95)
		t.Users = len(users[org])
	}
	finish(&s.Totals, "")
	for org, t := range s.ByOrg {
		finish(t, org)
	}

	for k, n := range outcomes {
		s.Outcomes = append(s.Outcomes, OutcomeCount{Org: k[0], Outcome: k[1], Level: Level(k[1]), Count: n})
	}
	sort.Slice(s.Outcomes, func(i, j int) bool {
		if s.Outcomes[i].Count != s.Outcomes[j].Count {
			return s.Outcomes[i].Count > s.Outcomes[j].Count
		}
		return s.Outcomes[i].Org+s.Outcomes[i].Outcome < s.Outcomes[j].Org+s.Outcomes[j].Outcome
	})
	for _, g := range errs {
		s.TopErrors = append(s.TopErrors, *g)
	}
	sort.Slice(s.TopErrors, func(i, j int) bool {
		if s.TopErrors[i].Count != s.TopErrors[j].Count {
			return s.TopErrors[i].Count > s.TopErrors[j].Count
		}
		return s.TopErrors[i].Last > s.TopErrors[j].Last
	})
	if len(s.TopErrors) > 15 {
		s.TopErrors = s.TopErrors[:15]
	}
	s.RecentFailures = newest(failures, 50)
	s.Recent = newest(events, 50)

	s.OrgEvents, err = m.orgEvents(ctx, now.Add(-30*24*time.Hour))
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (m *Monitor) orgEvents(ctx context.Context, since time.Time) ([]OrgEvent, error) {
	rows, err := m.db.QueryContext(ctx,
		`SELECT ts, org, up, error FROM org_events WHERE ts >= ? ORDER BY ts DESC LIMIT 30`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrgEvent{}
	for rows.Next() {
		var e OrgEvent
		if err := rows.Scan(&e.Time, &e.Org, &e.Up, &e.Error); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func newest(events []EventView, n int) []EventView {
	out := make([]EventView, 0, min(n, len(events)))
	for i := len(events) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, events[i])
	}
	return out
}

func percentile(values []int64, p float64) int64 {
	if len(values) == 0 {
		return 0
	}
	v := append([]int64(nil), values...)
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	i := int(float64(len(v)-1)*p + 0.5)
	return v[i]
}

var (
	idLike     = regexp.MustCompile(`[A-Za-z0-9_-]{8,}`)
	longNumber = regexp.MustCompile(`\d{4,}`)
	spaces     = regexp.MustCompile(`\s+`)
)

// normalizeError makes similar errors group together: IDs (long tokens
// with digits in them) and long numbers become #, and the text is cut to
// 160 characters.
func normalizeError(e string) string {
	e = idLike.ReplaceAllStringFunc(e, func(tok string) string {
		if strings.ContainsAny(tok, "0123456789") {
			return "#"
		}
		return tok
	})
	e = longNumber.ReplaceAllString(e, "#")
	e = strings.TrimSpace(spaces.ReplaceAllString(e, " "))
	if len(e) > 160 {
		e = e[:160] + "…"
	}
	return e
}
