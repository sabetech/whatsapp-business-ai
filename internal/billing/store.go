package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Store keeps subscriptions, payments and monthly usage in a SQLite file.
//
// A subscription belongs to "subjects", the things a family shares: for a
// school parent, their children's student IDs. A payment by one parent
// covers every subject they paid for, so the other parent's phone is
// covered too.
type Store struct {
	db *sql.DB
}

// OpenStore opens (creating if needed) the SQLite file at path. Use
// ":memory:" in tests.
func OpenStore(path string) (*Store, error) {
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: writes are rare and SQLite serializes them anyway.
	db.SetMaxOpenConns(1)

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS subjects (
			org         TEXT NOT NULL,
			subject     TEXT NOT NULL,
			trial_start INTEGER NOT NULL,
			paid_until  INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (org, subject)
		);
		CREATE TABLE IF NOT EXISTS payments (
			reference TEXT PRIMARY KEY,
			org       TEXT NOT NULL,
			phone     TEXT NOT NULL,
			plan      TEXT NOT NULL,
			amount    INTEGER NOT NULL,
			currency  TEXT NOT NULL,
			days      INTEGER NOT NULL,
			subjects  TEXT NOT NULL,
			url       TEXT NOT NULL,
			status    TEXT NOT NULL,
			created   INTEGER NOT NULL,
			paid_at   INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS payments_by_phone ON payments (org, phone, status, created);
		CREATE TABLE IF NOT EXISTS usage (
			org   TEXT NOT NULL,
			phone TEXT NOT NULL,
			month TEXT NOT NULL,
			count INTEGER NOT NULL,
			PRIMARY KEY (org, phone, month)
		);`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("prepare billing database: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Access is what a family has.
type Access struct {
	// TrialStart is when the family first used the service.
	TrialStart time.Time
	// PaidUntil is the end of the latest paid period (zero if never paid).
	PaidUntil time.Time
	// Started is true when this call began the family's free trial.
	Started bool
}

// Access returns the family's trial and paid period, starting the trial
// for subjects seen for the first time. A new subject joins the family's
// existing trial, so a newly enrolled child does not restart it.
func (s *Store) Access(ctx context.Context, org string, subjects []string, now time.Time) (Access, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Access{}, err
	}
	defer tx.Rollback()

	acc, missing, err := family(ctx, tx, org, subjects)
	if err != nil {
		return Access{}, err
	}
	if len(missing) > 0 {
		start := acc.TrialStart
		if start.IsZero() {
			start = now
			acc.TrialStart = now
			acc.Started = true
		}
		for _, sub := range missing {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO subjects (org, subject, trial_start) VALUES (?, ?, ?)`,
				org, sub, start.Unix()); err != nil {
				return Access{}, err
			}
		}
	}
	return acc, tx.Commit()
}

// family reads the subjects' earliest trial start and latest paid period,
// and which subjects are not recorded yet.
func family(ctx context.Context, tx *sql.Tx, org string, subjects []string) (Access, []string, error) {
	var (
		acc     Access
		missing []string
	)
	for _, sub := range subjects {
		var trial, paid int64
		err := tx.QueryRowContext(ctx,
			`SELECT trial_start, paid_until FROM subjects WHERE org = ? AND subject = ?`,
			org, sub).Scan(&trial, &paid)
		if errors.Is(err, sql.ErrNoRows) {
			missing = append(missing, sub)
			continue
		}
		if err != nil {
			return Access{}, nil, err
		}
		if t := time.Unix(trial, 0); acc.TrialStart.IsZero() || t.Before(acc.TrialStart) {
			acc.TrialStart = t
		}
		if paid > 0 {
			if p := time.Unix(paid, 0); p.After(acc.PaidUntil) {
				acc.PaidUntil = p
			}
		}
	}
	return acc, missing, nil
}

// Usage returns how many questions phone asked in month ("2006-01").
func (s *Store) Usage(ctx context.Context, org, phone, month string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count FROM usage WHERE org = ? AND phone = ? AND month = ?`,
		org, phone, month).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// AddUsage counts one answered question.
func (s *Store) AddUsage(ctx context.Context, org, phone, month string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO usage (org, phone, month, count) VALUES (?, ?, ?, 1)
		ON CONFLICT (org, phone, month) DO UPDATE SET count = count + 1`,
		org, phone, month)
	return err
}

// Payment is a started or completed payment.
type Payment struct {
	Reference string
	Org       string
	Phone     string
	Plan      string
	Amount    int64
	Currency  string
	Days      int
	Subjects  []string
	URL       string
	Status    string // "pending" or "paid"
	Created   time.Time
}

const (
	statusPending = "pending"
	statusPaid    = "paid"
)

// AddPayment records a payment link that was just created.
func (s *Store) AddPayment(ctx context.Context, p Payment) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO payments (reference, org, phone, plan, amount, currency, days, subjects, url, status, created)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Reference, p.Org, p.Phone, p.Plan, p.Amount, p.Currency, p.Days,
		strings.Join(p.Subjects, ","), p.URL, statusPending, p.Created.Unix())
	return err
}

const paymentColumns = `reference, org, phone, plan, amount, currency, days, subjects, url, status, created`

func scanPayment(row interface{ Scan(...any) error }) (*Payment, error) {
	var (
		p        Payment
		subjects string
		created  int64
	)
	if err := row.Scan(&p.Reference, &p.Org, &p.Phone, &p.Plan, &p.Amount, &p.Currency,
		&p.Days, &subjects, &p.URL, &p.Status, &created); err != nil {
		return nil, err
	}
	if subjects != "" {
		p.Subjects = strings.Split(subjects, ",")
	}
	p.Created = time.Unix(created, 0)
	return &p, nil
}

// Payment returns a payment by reference, or (nil, nil) if there is none.
func (s *Store) Payment(ctx context.Context, reference string) (*Payment, error) {
	p, err := scanPayment(s.db.QueryRowContext(ctx,
		`SELECT `+paymentColumns+` FROM payments WHERE reference = ?`, reference))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// Pending returns phone's unpaid payments created since, newest first.
func (s *Store) Pending(ctx context.Context, org, phone string, since time.Time) ([]*Payment, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+paymentColumns+` FROM payments
		WHERE org = ? AND phone = ? AND status = ? AND created >= ?
		ORDER BY created DESC LIMIT 20`,
		org, phone, statusPending, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Payment
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Complete marks a pending payment paid and extends its family's paid
// period by the payment's days, starting from the later of now, the end
// of the current paid period and the end of the free trial. It returns the
// new end of the paid period, and false if the payment was already
// completed (nothing changes).
func (s *Store) Complete(ctx context.Context, reference string, now time.Time, freeDays int) (time.Time, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, false, err
	}
	defer tx.Rollback()

	p, err := scanPayment(tx.QueryRowContext(ctx,
		`SELECT `+paymentColumns+` FROM payments WHERE reference = ?`, reference))
	if err != nil {
		return time.Time{}, false, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE payments SET status = ?, paid_at = ? WHERE reference = ? AND status = ?`,
		statusPaid, now.Unix(), reference, statusPending)
	if err != nil {
		return time.Time{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return time.Time{}, false, nil
	}

	acc, missing, err := family(ctx, tx, p.Org, p.Subjects)
	if err != nil {
		return time.Time{}, false, err
	}
	trialStart := acc.TrialStart
	if trialStart.IsZero() {
		trialStart = now
	}
	start := now
	if end := trialStart.AddDate(0, 0, freeDays); end.After(start) {
		start = end
	}
	if acc.PaidUntil.After(start) {
		start = acc.PaidUntil
	}
	until := start.AddDate(0, 0, p.Days)

	for _, sub := range missing {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO subjects (org, subject, trial_start) VALUES (?, ?, ?)`,
			p.Org, sub, trialStart.Unix()); err != nil {
			return time.Time{}, false, err
		}
	}
	for _, sub := range p.Subjects {
		if _, err := tx.ExecContext(ctx,
			`UPDATE subjects SET paid_until = ? WHERE org = ? AND subject = ?`,
			until.Unix(), p.Org, sub); err != nil {
			return time.Time{}, false, err
		}
	}
	return until, true, tx.Commit()
}

// OrgStats summarizes one organization's subscriptions for the dashboard.
type OrgStats struct {
	Org string `json:"org"`
	// Payments and Revenue (smallest unit, per currency) since the given
	// time.
	Payments int              `json:"payments"`
	Revenue  map[string]int64 `json:"revenue"`
	// Students covered now by a paid period, and by the free trial only.
	PaidStudents  int `json:"paid_students"`
	TrialStudents int `json:"trial_students"`
	// PendingLinks are payment links created since and not paid.
	PendingLinks int `json:"pending_links"`
}

// Stats summarizes every organization's subscriptions. freeDays gives each
// organization's free trial length.
func (s *Store) Stats(ctx context.Context, since, now time.Time, freeDays map[string]int) ([]OrgStats, error) {
	out := []OrgStats{}
	for org, days := range freeDays {
		st := OrgStats{Org: org, Revenue: map[string]int64{}}
		rows, err := s.db.QueryContext(ctx, `
			SELECT status, currency, COUNT(*), COALESCE(SUM(amount), 0) FROM payments
			WHERE org = ? AND ((status = ? AND paid_at >= ?) OR (status = ? AND created >= ?))
			GROUP BY status, currency`,
			org, statusPaid, since.Unix(), statusPending, since.Unix())
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var status, currency string
			var n int
			var sum int64
			if err := rows.Scan(&status, &currency, &n, &sum); err != nil {
				rows.Close()
				return nil, err
			}
			if status == statusPaid {
				st.Payments += n
				st.Revenue[currency] += sum
			} else {
				st.PendingLinks += n
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		trialCutoff := now.AddDate(0, 0, -days).Unix()
		err = s.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(paid_until > ?), 0), COALESCE(SUM(paid_until <= ? AND trial_start > ?), 0)
			FROM subjects WHERE org = ?`,
			now.Unix(), now.Unix(), trialCutoff, org).Scan(&st.PaidStudents, &st.TrialStudents)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}
