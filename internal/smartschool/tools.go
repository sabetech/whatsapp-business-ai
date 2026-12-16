package smartschool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"opk-whatsapp-ai/internal/tools"
)

// ParentTools returns the tools for a parent, limited to their children.
func (s *School) ParentTools(children []int64) []tools.Tool {
	sc := Scope{StudentIDs: children}
	return []tools.Tool{
		s.listChildrenTool(sc),
		s.attendanceTool(sc),
		s.feesTool(sc),
		s.resultsTool(sc),
		s.homeworkTool(sc),
	}
}

// StaffTools returns the student tools for staff, who may read any student.
func (s *School) StaffTools() []tools.Tool {
	sc := Scope{All: true}
	return []tools.Tool{
		s.findStudentTool(),
		s.attendanceTool(sc),
		s.feesTool(sc),
		s.feeBalancesTool(),
		s.resultsTool(sc),
		s.homeworkTool(sc),
	}
}

func decode(raw json.RawMessage, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

const studentParam = `"student_id": {"type": "integer", "description": "The student's id (from list_my_children or find_student). May be omitted when a parent has only one child."}`

// ---- list_my_children ----------------------------------------------------

func (s *School) listChildrenTool(sc Scope) tools.Tool {
	return tools.New(
		"list_my_children",
		"Lists the parent's children at the school with their id, admission number and current class. Call it first when the parent has more than one child or names a child.",
		`{"type": "object", "properties": {}, "additionalProperties": false}`,
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			var out []map[string]any
			for _, id := range sc.StudentIDs {
				e, err := s.enrolment(ctx, id)
				if err != nil {
					continue // not enrolled this session
				}
				out = append(out, e.summary())
			}
			return map[string]any{"children": out}, nil
		},
	)
}

// ---- find_student (staff) ------------------------------------------------

func (s *School) findStudentTool() tools.Tool {
	return tools.New(
		"find_student",
		"Finds active students by name or admission number, with their id and current class. Use it before the student_* tools when staff name a student.",
		`{"type": "object", "properties": {
			"query": {"type": "string", "description": "Part of the student's name, or their admission number."}
		}, "required": ["query"], "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := decode(raw, &args); err != nil {
				return nil, err
			}
			q := strings.TrimSpace(args.Query)
			if len(q) < 2 {
				return nil, fmt.Errorf("query must be at least 2 characters")
			}
			sess, err := s.currentSession(ctx)
			if err != nil {
				return nil, err
			}

			like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
			rows, err := s.db.QueryContext(ctx, `
				SELECT st.id, st.firstname, st.middlename, st.lastname, st.admission_no, c.class, sec.section
				FROM students st
				LEFT JOIN student_session ss ON ss.student_id = st.id AND ss.session_id = ?
				LEFT JOIN classes c ON c.id = ss.class_id
				LEFT JOIN sections sec ON sec.id = ss.section_id
				WHERE st.is_active = 'yes' AND (
					st.admission_no = ? OR
					CONCAT_WS(' ', st.firstname, st.middlename, st.lastname) LIKE ? OR
					CONCAT_WS(' ', st.firstname, st.lastname) LIKE ?)
				ORDER BY st.firstname, st.lastname
				LIMIT 21`, sess.ID, q, like, like)
			if err != nil {
				return nil, fmt.Errorf("find student: %w", err)
			}
			defer rows.Close()

			var out []map[string]any
			for rows.Next() {
				var id int64
				var first, middle, last, adm, class, section sql.NullString
				if err := rows.Scan(&id, &first, &middle, &last, &adm, &class, &section); err != nil {
					return nil, err
				}
				out = append(out, map[string]any{
					"student_id":   id,
					"name":         fullName(first.String, middle.String, last.String),
					"admission_no": adm.String,
					"class":        strings.TrimSpace(class.String + " " + section.String),
				})
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			res := map[string]any{"students": out, "session": sess.Name}
			if len(out) > 20 {
				res["students"] = out[:20]
				res["note"] = "More than 20 matches; ask for a fuller name or the admission number."
			}
			return res, nil
		},
	)
}

// ---- student_attendance --------------------------------------------------

func (s *School) attendanceTool(sc Scope) tools.Tool {
	return tools.New(
		"student_attendance",
		"A student's daily attendance over a date range (default: the last 30 days): days marked per type (present, absent, late, ...) and the dates of every day not marked present.",
		`{"type": "object", "properties": {
			`+studentParam+`,
			"from": {"type": "string", "description": "Start date YYYY-MM-DD (inclusive)."},
			"to": {"type": "string", "description": "End date YYYY-MM-DD (inclusive). Defaults to today."}
		}, "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				StudentID int64  `json:"student_id"`
				From      string `json:"from"`
				To        string `json:"to"`
			}
			if err := decode(raw, &args); err != nil {
				return nil, err
			}
			id, err := sc.student(args.StudentID)
			if err != nil {
				return nil, err
			}
			from, to, err := s.dateRange(args.From, args.To, 30)
			if err != nil {
				return nil, err
			}
			e, err := s.enrolment(ctx, id)
			if err != nil {
				return nil, err
			}

			rows, err := s.db.QueryContext(ctx, `
				SELECT a.date, COALESCE(t.type, ''), COALESCE(t.key_value, ''), COALESCE(a.remark, '')
				FROM student_attendences a
				LEFT JOIN attendence_type t ON t.id = a.attendence_type_id
				WHERE a.student_session_id = ? AND a.date BETWEEN ? AND ?
				ORDER BY a.date`, e.StudentSessionID, from, to)
			if err != nil {
				return nil, fmt.Errorf("read attendance: %w", err)
			}
			defer rows.Close()

			counts := map[string]int{}
			var notPresent []map[string]any
			days := 0
			for rows.Next() {
				var date sql.NullTime
				var typ, key, remark string
				if err := rows.Scan(&date, &typ, &key, &remark); err != nil {
					return nil, err
				}
				if typ == "" {
					typ = "Unknown"
				}
				days++
				counts[typ]++
				if !strings.EqualFold(key, "P") {
					d := map[string]any{"date": date.Time.Format(dateLayout), "status": typ}
					if remark != "" {
						d["remark"] = remark
					}
					notPresent = append(notPresent, d)
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}

			res := map[string]any{
				"student":       e.summary(),
				"from":          from,
				"to":            to,
				"days_recorded": days,
				"by_status":     counts,
			}
			if len(notPresent) > 40 {
				res["not_present_days"] = notPresent[len(notPresent)-40:]
				res["note"] = "Only the 40 most recent days not marked present are listed."
			} else {
				res["not_present_days"] = notPresent
			}
			if days == 0 {
				res["note"] = "No attendance was recorded for this student in this period."
			}
			return res, nil
		},
	)
}
