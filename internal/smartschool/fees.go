package smartschool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"opk-whatsapp-ai/internal/tools"
)

// payment is one entry of student_fees_deposite.amount_detail, which Smart
// School stores as a JSON object keyed by invoice number:
//
//	{"1": {"amount": "500.00", "amount_discount": "0", "amount_fine": "0",
//	       "date": "2026-09-10", "payment_mode": "Cash", ...}}
type payment struct {
	Amount   float64
	Discount float64
	Fine     float64
	Date     string
	Mode     string
}

// parsePayments reads an amount_detail value. Amounts may be strings or
// numbers; unreadable entries are skipped.
func parsePayments(detail string) []payment {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return nil
	}
	var raw map[string]map[string]any
	if err := json.Unmarshal([]byte(detail), &raw); err != nil {
		// Some versions store a JSON array instead of an object.
		var list []map[string]any
		if err := json.Unmarshal([]byte(detail), &list); err != nil {
			return nil
		}
		raw = map[string]map[string]any{}
		for i, m := range list {
			raw[strconv.Itoa(i)] = m
		}
	}

	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []payment
	for _, k := range keys {
		m := raw[k]
		out = append(out, payment{
			Amount:   number(m["amount"]),
			Discount: number(m["amount_discount"]),
			Fine:     number(m["amount_fine"]),
			Date:     str(m["date"]),
			Mode:     str(m["payment_mode"]),
		})
	}
	return out
}

func number(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case string:
		f, _ := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(t), ",", ""), 64)
		return f
	}
	return 0
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// feeLine is one fee a student owes this session.
type feeLine struct {
	Group    string
	Type     string
	Amount   float64
	DueDate  string
	Paid     float64
	Discount float64
	Fine     float64
	LastPaid string
}

func (f *feeLine) balance() float64 { return round2(f.Amount - f.Paid - f.Discount) }

func (f *feeLine) add(p payment) {
	f.Paid += p.Amount
	f.Discount += p.Discount
	f.Fine += p.Fine
	if p.Date > f.LastPaid {
		f.LastPaid = p.Date
	}
}

func (s *School) feesTool(sc Scope) tools.Tool {
	return tools.New(
		"student_fees",
		"A student's fees for the current session: each fee (including transport) with amount, due date, amount paid, discount and balance, plus totals and what is overdue. Fines for late payment are listed only once paid.",
		`{"type": "object", "properties": {`+studentParam+`}, "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				StudentID int64 `json:"student_id"`
			}
			if err := decode(raw, &args); err != nil {
				return nil, err
			}
			id, err := sc.student(args.StudentID)
			if err != nil {
				return nil, err
			}
			e, err := s.enrolment(ctx, id)
			if err != nil {
				return nil, err
			}
			lines, err := s.feeLines(ctx, e.StudentSessionID)
			if err != nil {
				return nil, err
			}
			return s.feeSummary(e, lines), nil
		},
	)
}

// feeLines reads the regular and transport fees of a student-session, with
// payments applied.
func (s *School) feeLines(ctx context.Context, studentSessionID int64) ([]*feeLine, error) {
	type key struct{ master, feetype, transport int64 }
	lines := map[key]*feeLine{}
	var order []key

	// Regular fees: the fee groups assigned to the student, each with its
	// fee types. A system group (is_system = 1) carries a balance brought
	// forward, whose amount is on student_fees_master.
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.is_system, m.amount, COALESCE(g.name, ''), COALESCE(ft.type, ''),
		       gf.id, gf.amount, gf.due_date
		FROM student_fees_master m
		JOIN fee_session_groups fsg ON fsg.id = m.fee_session_group_id
		JOIN fee_groups g ON g.id = fsg.fee_groups_id
		JOIN fee_groups_feetype gf ON gf.fee_session_group_id = fsg.id
		JOIN feetype ft ON ft.id = gf.feetype_id
		WHERE m.student_session_id = ?
		ORDER BY gf.due_date, m.id, gf.id`, studentSessionID)
	if err != nil {
		return nil, fmt.Errorf("read fees: %w", err)
	}
	for rows.Next() {
		var masterID, gfID int64
		var isSystem int
		var masterAmount, gfAmount sql.NullFloat64
		var group, typ string
		var due sql.NullTime
		if err := rows.Scan(&masterID, &isSystem, &masterAmount, &group, &typ, &gfID, &gfAmount, &due); err != nil {
			rows.Close()
			return nil, err
		}
		amount := gfAmount.Float64
		if isSystem == 1 {
			amount = masterAmount.Float64
		}
		k := key{master: masterID, feetype: gfID}
		lines[k] = &feeLine{Group: group, Type: typ, Amount: amount, DueDate: dateString(due)}
		order = append(order, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Transport fees: one per month, priced by the pickup point.
	rows, err = s.db.QueryContext(ctx, `
		SELECT tf.id, COALESCE(fm.month, ''), fm.due_date, rp.fees
		FROM student_transport_fees tf
		JOIN transport_feemaster fm ON fm.id = tf.transport_feemaster_id
		LEFT JOIN route_pickup_point rp ON rp.id = tf.route_pickup_point_id
		WHERE tf.student_session_id = ?
		ORDER BY fm.due_date, tf.id`, studentSessionID)
	if err != nil {
		return nil, fmt.Errorf("read transport fees: %w", err)
	}
	for rows.Next() {
		var tfID int64
		var month string
		var due sql.NullTime
		var fees sql.NullFloat64
		if err := rows.Scan(&tfID, &month, &due, &fees); err != nil {
			rows.Close()
			return nil, err
		}
		k := key{transport: tfID}
		lines[k] = &feeLine{Group: "Transport", Type: strings.TrimSpace("Transport " + month), Amount: fees.Float64, DueDate: dateString(due)}
		order = append(order, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Payments, matched to their fee line.
	rows, err = s.db.QueryContext(ctx, `
		SELECT COALESCE(d.student_fees_master_id, 0), COALESCE(d.fee_groups_feetype_id, 0),
		       COALESCE(d.student_transport_fee_id, 0), COALESCE(d.amount_detail, '')
		FROM student_fees_deposite d
		LEFT JOIN student_fees_master m ON m.id = d.student_fees_master_id
		LEFT JOIN student_transport_fees tf ON tf.id = d.student_transport_fee_id
		WHERE m.student_session_id = ? OR tf.student_session_id = ?`, studentSessionID, studentSessionID)
	if err != nil {
		return nil, fmt.Errorf("read fee payments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var master, feetype, transport int64
		var detail string
		if err := rows.Scan(&master, &feetype, &transport, &detail); err != nil {
			return nil, err
		}
		k := key{master: master, feetype: feetype}
		if transport != 0 {
			k = key{transport: transport}
		}
		line := lines[k]
		if line == nil {
			continue
		}
		for _, p := range parsePayments(detail) {
			line.add(p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]*feeLine, 0, len(order))
	for _, k := range order {
		out = append(out, lines[k])
	}
	return out, nil
}

func (s *School) feeSummary(e *enrolment, lines []*feeLine) map[string]any {
	today := s.today().Format(dateLayout)
	var total, paid, discount, fine, balance, overdue float64
	items := make([]map[string]any, 0, len(lines))

	for _, l := range lines {
		b := l.balance()
		total += l.Amount
		paid += l.Paid
		discount += l.Discount
		fine += l.Fine
		balance += b

		status := "paid"
		switch {
		case b > 0 && l.DueDate != "" && l.DueDate < today:
			status = "overdue"
			overdue += b
		case b > 0 && l.Paid+l.Discount > 0:
			status = "partly paid"
		case b > 0:
			status = "unpaid"
		}

		item := map[string]any{
			"fee":     l.Type,
			"group":   l.Group,
			"amount":  round2(l.Amount),
			"paid":    round2(l.Paid),
			"balance": b,
			"status":  status,
		}
		if l.DueDate != "" {
			item["due_date"] = l.DueDate
		}
		if l.Discount > 0 {
			item["discount"] = round2(l.Discount)
		}
		if l.Fine > 0 {
			item["fine_paid"] = round2(l.Fine)
		}
		if l.LastPaid != "" {
			item["last_payment"] = l.LastPaid
		}
		items = append(items, item)
	}

	res := map[string]any{
		"student": e.summary(),
		"fees":    items,
		"totals": map[string]any{
			"amount":   round2(total),
			"paid":     round2(paid),
			"discount": round2(discount),
			"balance":  round2(balance),
			"overdue":  round2(overdue),
		},
	}
	if fine > 0 {
		res["totals"].(map[string]any)["fines_paid"] = round2(fine)
	}
	if len(items) == 0 {
		res["note"] = "No fees are assigned to this student for the current session."
	}
	return res
}

func dateString(t sql.NullTime) string {
	if !t.Valid || t.Time.IsZero() || t.Time.Year() < 1900 {
		return ""
	}
	return t.Time.Format(dateLayout)
}
