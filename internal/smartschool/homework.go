package smartschool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"opk-whatsapp-ai/internal/tools"
)

func (s *School) homeworkTool(sc Scope) tools.Tool {
	return tools.New(
		"student_homework",
		"Homework set for a student's class over a date range (default: the last 14 days, plus anything due from today on): subject, set and due dates, the task, whether the student submitted it, and the teacher's evaluation if marked.",
		`{"type": "object", "properties": {
			`+studentParam+`,
			"from": {"type": "string", "description": "Earliest homework date YYYY-MM-DD (inclusive)."},
			"to": {"type": "string", "description": "Latest homework date YYYY-MM-DD (inclusive). Defaults to today."},
			"pending_only": {"type": "boolean", "description": "Only homework not yet submitted whose due date is today or later."}
		}, "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				StudentID   int64  `json:"student_id"`
				From        string `json:"from"`
				To          string `json:"to"`
				PendingOnly bool   `json:"pending_only"`
			}
			if err := decode(raw, &args); err != nil {
				return nil, err
			}
			id, err := sc.student(args.StudentID)
			if err != nil {
				return nil, err
			}
			from, to, err := s.dateRange(args.From, args.To, 14)
			if err != nil {
				return nil, err
			}
			e, err := s.enrolment(ctx, id)
			if err != nil {
				return nil, err
			}
			today := s.today().Format(dateLayout)

			rows, err := s.db.QueryContext(ctx, `
				SELECT h.id, h.homework_date, h.submit_date, COALESCE(sub.name, ''), COALESCE(h.description, ''), h.marks,
				       EXISTS (SELECT 1 FROM submit_assignment sa WHERE sa.homework_id = h.id AND sa.student_id = ?),
				       ev.status, ev.marks, ev.note
				FROM homework h
				LEFT JOIN subjects sub ON sub.id = h.subject_id
				LEFT JOIN homework_evaluation ev ON ev.id = (
					SELECT MAX(e2.id) FROM homework_evaluation e2 WHERE e2.homework_id = h.id AND e2.student_id = ?)
				WHERE h.class_id = ? AND h.section_id = ? AND h.session_id = ?
				  AND (h.homework_date BETWEEN ? AND ? OR h.submit_date >= ?)
				ORDER BY h.homework_date DESC, h.id DESC
				LIMIT 50`,
				e.StudentID, e.StudentID, e.ClassID, e.SectionID, e.Session.ID, from, to, today)
			if err != nil {
				return nil, fmt.Errorf("read homework: %w", err)
			}
			defer rows.Close()

			var items []map[string]any
			for rows.Next() {
				var hid int64
				var set, due sql.NullTime
				var subject, desc string
				var marks sql.NullFloat64
				var submitted bool
				var evStatus, evNote sql.NullString
				var evMarks sql.NullFloat64
				if err := rows.Scan(&hid, &set, &due, &subject, &desc, &marks, &submitted, &evStatus, &evMarks, &evNote); err != nil {
					return nil, err
				}
				dueDate := dateString(due)
				if args.PendingOnly && (submitted || evStatus.Valid || (dueDate != "" && dueDate < today)) {
					continue
				}

				item := map[string]any{
					"subject":   subject,
					"set_on":    dateString(set),
					"due":       dueDate,
					"task":      plainText(desc, 400),
					"submitted": submitted,
				}
				if marks.Valid && marks.Float64 > 0 {
					item["max_marks"] = round2(marks.Float64)
				}
				if evStatus.Valid || evMarks.Valid {
					ev := map[string]any{}
					if s := strings.TrimSpace(evStatus.String); s != "" {
						ev["status"] = s
					}
					if evMarks.Valid {
						ev["marks"] = round2(evMarks.Float64)
					}
					if n := plainText(evNote.String, 200); n != "" {
						ev["note"] = n
					}
					item["evaluation"] = ev
				}
				if !submitted && !evStatus.Valid && dueDate != "" && dueDate < today {
					item["overdue"] = true
				}
				items = append(items, item)
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}

			res := map[string]any{"student": e.summary(), "from": from, "to": to, "homework": items}
			if len(items) == 0 {
				res["homework"] = []map[string]any{}
				res["note"] = "No homework found for this student's class in this period."
			}
			return res, nil
		},
	)
}
