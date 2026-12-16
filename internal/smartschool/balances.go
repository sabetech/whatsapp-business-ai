package smartschool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"opk-whatsapp-ai/internal/tools"
)

const (
	balancesDefaultLimit = 20
	balancesMaxLimit     = 100
)

// feeBalancesTool answers school-wide fee questions (who owes the most, how
// much a class owes) in one call, computing every student's balance the same
// way student_fees does. Staff only: it reads every student.
func (s *School) feeBalancesTool() tools.Tool {
	return tools.New(
		"fee_balances",
		"Fee balances across the school for the current session, computed with payments applied: totals, a breakdown by class, and the students who owe the most (largest balance first). Optionally for one class or section. Use it for questions like who owes fees, who owes the most, or how much a class owes.",
		`{"type": "object", "properties": {
			"class": {"type": "string", "description": "Only this class, by name as the school writes it (e.g. JHS 1). Omit for the whole school."},
			"section": {"type": "string", "description": "Only this section of the class (e.g. A). Needs class."},
			"overdue_only": {"type": "boolean", "description": "Rank and list students by overdue amount (past due date) instead of total balance."},
			"limit": {"type": "integer", "description": "How many students to list (default 20, at most 100)."}
		}, "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Class       string `json:"class"`
				Section     string `json:"section"`
				OverdueOnly bool   `json:"overdue_only"`
				Limit       int    `json:"limit"`
			}
			if err := decode(raw, &args); err != nil {
				return nil, err
			}
			return s.feeBalances(ctx, strings.TrimSpace(args.Class), strings.TrimSpace(args.Section), args.OverdueOnly, args.Limit)
		},
	)
}

type studentBalance struct {
	e                                        *enrolment
	amount, paid, discount, balance, overdue float64
}

func (s *School) feeBalances(ctx context.Context, className, sectionName string, overdueOnly bool, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = balancesDefaultLimit
	}
	limit = min(limit, balancesMaxLimit)
	if sectionName != "" && className == "" {
		return nil, fmt.Errorf("section needs class too")
	}

	sess, err := s.currentSession(ctx)
	if err != nil {
		return nil, err
	}
	where := "ss.session_id = ? AND ss.student_id IN (SELECT id FROM students WHERE is_active = 'yes')"
	args := []any{sess.ID}
	if className != "" {
		id, err := s.lookupName(ctx, "classes", "class", className)
		if err != nil {
			return nil, err
		}
		where += " AND ss.class_id = ?"
		args = append(args, id)
	}
	if sectionName != "" {
		id, err := s.lookupName(ctx, "sections", "section", sectionName)
		if err != nil {
			return nil, err
		}
		where += " AND ss.section_id = ?"
		args = append(args, id)
	}

	students, err := s.enrolmentsWhere(ctx, sess, where, args...)
	if err != nil {
		return nil, err
	}
	lines, err := s.feeLinesWhere(ctx, where, args...)
	if err != nil {
		return nil, err
	}

	today := s.today().Format(dateLayout)
	type classTotal struct {
		Class            string
		Students, Owing  int
		Balance, Overdue float64
	}
	classes := map[string]*classTotal{}
	var all []studentBalance
	var total studentBalance
	owing := 0
	for _, e := range students {
		b := studentBalance{e: e}
		for _, l := range lines[e.StudentSessionID] {
			lb := l.balance()
			b.amount += l.Amount
			b.paid += l.Paid
			b.discount += l.Discount
			b.balance += lb
			if lb > 0 && l.DueDate != "" && l.DueDate < today {
				b.overdue += lb
			}
		}
		total.amount += b.amount
		total.paid += b.paid
		total.discount += b.discount
		total.balance += b.balance
		total.overdue += b.overdue

		name := strings.TrimSpace(e.Class + " " + e.Section)
		c := classes[name]
		if c == nil {
			c = &classTotal{Class: name}
			classes[name] = c
		}
		c.Students++
		c.Balance += b.balance
		c.Overdue += b.overdue
		if round2(b.balance) > 0 {
			owing++
			c.Owing++
		}
		all = append(all, b)
	}

	rank := func(b studentBalance) float64 {
		if overdueOnly {
			return round2(b.overdue)
		}
		return round2(b.balance)
	}
	sort.SliceStable(all, func(i, j int) bool { return rank(all[i]) > rank(all[j]) })
	list := []map[string]any{}
	for _, b := range all {
		if len(list) == limit || rank(b) <= 0 {
			break
		}
		list = append(list, map[string]any{
			"student_id":   b.e.StudentID,
			"name":         b.e.Name,
			"admission_no": b.e.AdmissionNo,
			"class":        strings.TrimSpace(b.e.Class + " " + b.e.Section),
			"amount":       round2(b.amount),
			"paid":         round2(b.paid),
			"balance":      round2(b.balance),
			"overdue":      round2(b.overdue),
		})
	}

	byClass := make([]*classTotal, 0, len(classes))
	for _, c := range classes {
		byClass = append(byClass, c)
	}
	sort.Slice(byClass, func(i, j int) bool {
		if byClass[i].Balance != byClass[j].Balance {
			return byClass[i].Balance > byClass[j].Balance
		}
		return byClass[i].Class < byClass[j].Class
	})
	classRows := make([]map[string]any, 0, len(byClass))
	for _, c := range byClass {
		classRows = append(classRows, map[string]any{
			"class":          c.Class,
			"students":       c.Students,
			"students_owing": c.Owing,
			"balance":        round2(c.Balance),
			"overdue":        round2(c.Overdue),
		})
	}

	listed := "students with a balance, largest first"
	if overdueOnly {
		listed = "students with an overdue amount, largest first"
	}
	res := map[string]any{
		"session": sess.Name,
		"totals": map[string]any{
			"students":       len(students),
			"students_owing": owing,
			"amount":         round2(total.amount),
			"paid":           round2(total.paid),
			"discount":       round2(total.discount),
			"balance":        round2(total.balance),
			"overdue":        round2(total.overdue),
		},
		"by_class": classRows,
		"students": list,
		"listed":   listed,
	}
	if className != "" {
		res["class"] = strings.TrimSpace(className + " " + sectionName)
	}
	if n := countRanked(all, rank); n > len(list) {
		res["note"] = fmt.Sprintf("Showing %d of %d; raise limit (at most %d) to see more.", len(list), n, balancesMaxLimit)
	}
	return res, nil
}

func countRanked(all []studentBalance, rank func(studentBalance) float64) int {
	n := 0
	for _, b := range all {
		if rank(b) > 0 {
			n++
		}
	}
	return n
}

// lookupName finds a class or section id by its name, ignoring case and
// surrounding spaces. An unknown name lists the ones that exist.
func (s *School) lookupName(ctx context.Context, table, column, name string) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, `+column+` FROM `+table+` ORDER BY `+column)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var id int64
		var n sql.NullString
		if err := rows.Scan(&id, &n); err != nil {
			return 0, err
		}
		if strings.EqualFold(strings.TrimSpace(n.String), name) {
			return id, nil
		}
		names = append(names, strings.TrimSpace(n.String))
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("no %s named %q; the school's %s are: %s", column, name, table, strings.Join(names, ", "))
}

// enrolmentsWhere returns the student-sessions matching where (a condition
// on student_session, aliased ss), with names and classes.
func (s *School) enrolmentsWhere(ctx context.Context, sess session, where string, args ...any) ([]*enrolment, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ss.id, st.id, st.firstname, st.middlename, st.lastname, st.admission_no,
		       ss.class_id, ss.section_id, c.class, sec.section
		FROM student_session ss
		JOIN students st ON st.id = ss.student_id
		LEFT JOIN classes c ON c.id = ss.class_id
		LEFT JOIN sections sec ON sec.id = ss.section_id
		WHERE `+where+`
		ORDER BY ss.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read students: %w", err)
	}
	defer rows.Close()
	var out []*enrolment
	for rows.Next() {
		e := &enrolment{Session: sess}
		var first, middle, last, adm, class, section sql.NullString
		var classID, sectionID sql.NullInt64
		if err := rows.Scan(&e.StudentSessionID, &e.StudentID, &first, &middle, &last, &adm, &classID, &sectionID, &class, &section); err != nil {
			return nil, err
		}
		e.Name = fullName(first.String, middle.String, last.String)
		e.AdmissionNo = adm.String
		e.ClassID, e.SectionID = classID.Int64, sectionID.Int64
		e.Class, e.Section = class.String, section.String
		out = append(out, e)
	}
	return out, rows.Err()
}
