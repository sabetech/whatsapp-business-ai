package smartschool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"opk-whatsapp-ai/internal/tools"
)

// resultsTool reads Smart School's built-in exam module (exam_group_*).
// Only published exams are shown, so parents never see marks the school
// has not released.
func (s *School) resultsTool(sc Scope) tools.Tool {
	return tools.New(
		"student_exam_results",
		"A student's results in published exams this session: for each exam, marks per subject (with maximum, pass mark and grade), total, percentage, rank when generated, and the teacher's remark. Unpublished exams are never shown.",
		`{"type": "object", "properties": {
			`+studentParam+`,
			"exam": {"type": "string", "description": "Optional part of an exam name, e.g. 'mid term', to show only matching exams."}
		}, "additionalProperties": false}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				StudentID int64  `json:"student_id"`
				Exam      string `json:"exam"`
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
			exams, err := s.examResults(ctx, e, strings.TrimSpace(args.Exam))
			if err != nil {
				return nil, err
			}
			res := map[string]any{"student": e.summary(), "exams": exams}
			if len(exams) == 0 {
				res["note"] = "No published exam results for this student in the current session."
			}
			return res, nil
		},
	)
}

type grade struct {
	examType string
	name     string
	from     float64
	upto     float64
}

func (s *School) grades(ctx context.Context) ([]grade, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(exam_type, ''), COALESCE(name, ''), COALESCE(mark_from, 0), COALESCE(mark_upto, 0)
		FROM grades`)
	if err != nil {
		return nil, fmt.Errorf("read grades: %w", err)
	}
	defer rows.Close()
	var out []grade
	for rows.Next() {
		var g grade
		if err := rows.Scan(&g.examType, &g.name, &g.from, &g.upto); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// gradeFor returns the grade whose percentage band holds pct for the exam
// type, or "".
func gradeFor(grades []grade, examType string, pct float64) string {
	for _, g := range grades {
		if strings.EqualFold(g.examType, examType) && pct >= g.from && pct <= g.upto {
			return g.name
		}
	}
	return ""
}

func (s *School) examResults(ctx context.Context, e *enrolment, examFilter string) ([]map[string]any, error) {
	query := `
		SELECT es.id, COALESCE(x.exam, ''), x.date_from, x.date_to, COALESCE(g.name, ''), COALESCE(g.exam_type, ''),
		       x.is_rank_generated, es.` + "`rank`" + `, COALESCE(es.teacher_remark, '')
		FROM exam_group_class_batch_exam_students es
		JOIN exam_group_class_batch_exams x ON x.id = es.exam_group_class_batch_exam_id
		LEFT JOIN exam_groups g ON g.id = x.exam_group_id
		WHERE es.student_id = ? AND x.session_id = ? AND x.is_publish = 1`
	args := []any{e.StudentID, e.Session.ID}
	if examFilter != "" {
		query += " AND x.exam LIKE ?"
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(examFilter)+"%")
	}
	query += " ORDER BY x.date_from, x.id"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read exams: %w", err)
	}

	type exam struct {
		id       int64
		out      map[string]any
		examType string
	}
	var exams []*exam
	for rows.Next() {
		var esID int64
		var name, group, examType, remark string
		var from, to sql.NullTime
		var rankGenerated, rank sql.NullInt64
		if err := rows.Scan(&esID, &name, &from, &to, &group, &examType, &rankGenerated, &rank, &remark); err != nil {
			rows.Close()
			return nil, err
		}
		out := map[string]any{"exam": name, "exam_group": group}
		if d := dateString(from); d != "" {
			out["from"] = d
		}
		if d := dateString(to); d != "" {
			out["to"] = d
		}
		if rankGenerated.Int64 == 1 && rank.Int64 > 0 {
			out["rank"] = rank.Int64
		}
		if r := plainText(remark, 300); r != "" {
			out["teacher_remark"] = r
		}
		exams = append(exams, &exam{id: esID, out: out, examType: examType})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(exams) == 0 {
		return []map[string]any{}, nil
	}

	grades, err := s.grades(ctx)
	if err != nil {
		return nil, err
	}

	results := make([]map[string]any, 0, len(exams))
	for _, x := range exams {
		subjects, totals, err := s.subjectMarks(ctx, x.id, x.examType, grades)
		if err != nil {
			return nil, err
		}
		x.out["subjects"] = subjects
		for k, v := range totals {
			x.out[k] = v
		}
		results = append(results, x.out)
	}
	return results, nil
}

// subjectMarks returns one exam's marks per subject and its totals.
func (s *School) subjectMarks(ctx context.Context, examStudentID int64, examType string, grades []grade) ([]map[string]any, map[string]any, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(sub.name, ''), COALESCE(sub.code, ''), COALESCE(xs.max_marks, 0), COALESCE(xs.min_marks, 0),
		       r.get_marks, COALESCE(r.attendence, ''), COALESCE(r.note, '')
		FROM exam_group_exam_results r
		JOIN exam_group_class_batch_exam_subjects xs ON xs.id = r.exam_group_class_batch_exam_subject_id
		LEFT JOIN subjects sub ON sub.id = xs.subject_id
		WHERE r.exam_group_class_batch_exam_student_id = ?
		ORDER BY xs.date_from, sub.name`, examStudentID)
	if err != nil {
		return nil, nil, fmt.Errorf("read exam marks: %w", err)
	}
	defer rows.Close()

	var (
		subjects       []map[string]any
		got, maxMarks  float64
		failed, absent int
	)
	for rows.Next() {
		var name, code, attendance, note string
		var max, min float64
		var marks sql.NullFloat64
		if err := rows.Scan(&name, &code, &max, &min, &marks, &attendance, &note); err != nil {
			return nil, nil, err
		}
		sub := map[string]any{"subject": name, "max_marks": round2(max), "pass_marks": round2(min)}
		if code != "" {
			sub["code"] = code
		}
		if strings.EqualFold(attendance, "absent") {
			sub["status"] = "absent"
			absent++
			maxMarks += max
		} else if marks.Valid {
			sub["marks"] = round2(marks.Float64)
			got += marks.Float64
			maxMarks += max
			if max > 0 {
				pct := marks.Float64 / max * 100
				if g := gradeFor(grades, examType, pct); g != "" {
					sub["grade"] = g
				}
			}
			if marks.Float64 < min {
				sub["passed"] = false
				failed++
			}
		}
		if n := plainText(note, 200); n != "" {
			sub["note"] = n
		}
		subjects = append(subjects, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	totals := map[string]any{}
	if maxMarks > 0 {
		pct := got / maxMarks * 100
		totals["total_marks"] = round2(got)
		totals["total_max_marks"] = round2(maxMarks)
		totals["percentage"] = round2(pct)
		if g := gradeFor(grades, examType, pct); g != "" {
			totals["overall_grade"] = g
		}
	}
	if failed > 0 {
		totals["subjects_below_pass_mark"] = failed
	}
	if absent > 0 {
		totals["subjects_absent"] = absent
	}
	if subjects == nil {
		subjects = []map[string]any{}
	}
	return subjects, totals, nil
}
