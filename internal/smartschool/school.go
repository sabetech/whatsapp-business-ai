// Package smartschool answers questions about a school that runs the Smart
// School app (MySQL/MariaDB): who is asking (staff or parent, by phone),
// and what a parent may see about their own children.
//
// Isolation rule: parent tools take a Scope built in code from the parent's
// phone number. Every tool checks the requested student against it, so a
// parent can only ever read their own children, whatever the model asks.
package smartschool

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// School reads a Smart School database.
type School struct {
	db  *sql.DB
	loc *time.Location
	now func() time.Time
}

// New returns a School over a (read-only) connection. loc is the school's
// timezone, used for "today".
func New(db *sql.DB, loc *time.Location) *School {
	if loc == nil {
		loc = time.UTC
	}
	return &School{db: db, loc: loc, now: time.Now}
}

// Scope limits which students a caller may read.
type Scope struct {
	// All lets staff read any student.
	All bool
	// StudentIDs are a parent's children.
	StudentIDs []int64
}

// errNoStudent asks the model to say which child it means.
var errNoStudent = errors.New("student_id is required: call list_my_children (or find_student) and pass the student's id")

// student picks the student a tool should read: the requested one, if the
// scope allows it, or a parent's only child when none was named.
func (sc Scope) student(requested int64) (int64, error) {
	if requested == 0 {
		if !sc.All && len(sc.StudentIDs) == 1 {
			return sc.StudentIDs[0], nil
		}
		return 0, errNoStudent
	}
	if sc.All || slices.Contains(sc.StudentIDs, requested) {
		return requested, nil
	}
	return 0, fmt.Errorf("student %d is not one of this parent's children; only list_my_children's students can be looked up", requested)
}

// session is a Smart School academic session (school year).
type session struct {
	ID   int64
	Name string
}

// currentSession returns the session the school has set as current.
func (s *School) currentSession(ctx context.Context) (session, error) {
	var sess session
	err := s.db.QueryRowContext(ctx, `
		SELECT ss.id, COALESCE(ss.session, '')
		FROM sch_settings st
		JOIN sessions ss ON ss.id = st.session_id
		ORDER BY st.id
		LIMIT 1`).Scan(&sess.ID, &sess.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return sess, fmt.Errorf("the school has no current session set")
	}
	if err != nil {
		return sess, fmt.Errorf("read current session: %w", err)
	}
	return sess, nil
}

// enrolment is a student's place in the current session.
type enrolment struct {
	StudentID        int64
	StudentSessionID int64
	Name             string
	AdmissionNo      string
	ClassID          int64
	SectionID        int64
	Class            string
	Section          string
	Session          session
}

// enrolment returns the student's current-session class and section.
func (s *School) enrolment(ctx context.Context, studentID int64) (*enrolment, error) {
	sess, err := s.currentSession(ctx)
	if err != nil {
		return nil, err
	}

	e := &enrolment{StudentID: studentID, Session: sess}
	var first, middle, last, adm sql.NullString
	var classID, sectionID sql.NullInt64
	var class, section sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT ss.id, st.firstname, st.middlename, st.lastname, st.admission_no,
		       ss.class_id, ss.section_id, c.class, sec.section
		FROM student_session ss
		JOIN students st ON st.id = ss.student_id
		LEFT JOIN classes c ON c.id = ss.class_id
		LEFT JOIN sections sec ON sec.id = ss.section_id
		WHERE ss.student_id = ? AND ss.session_id = ?
		ORDER BY ss.id DESC
		LIMIT 1`, studentID, sess.ID).Scan(&e.StudentSessionID, &first, &middle, &last, &adm, &classID, &sectionID, &class, &section)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("student %d is not enrolled in the current session (%s)", studentID, sess.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("read enrolment: %w", err)
	}
	e.Name = fullName(first.String, middle.String, last.String)
	e.AdmissionNo = adm.String
	e.ClassID, e.SectionID = classID.Int64, sectionID.Int64
	e.Class, e.Section = class.String, section.String
	return e, nil
}

func (e *enrolment) summary() map[string]any {
	return map[string]any{
		"student_id":   e.StudentID,
		"name":         e.Name,
		"admission_no": e.AdmissionNo,
		"class":        strings.TrimSpace(e.Class + " " + e.Section),
		"session":      e.Session.Name,
	}
}

func fullName(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func (s *School) today() time.Time {
	n := s.now().In(s.loc)
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, s.loc)
}

const dateLayout = "2006-01-02"

// dateRange parses inclusive YYYY-MM-DD dates; missing values default to
// the defaultDays days ending today.
func (s *School) dateRange(from, to string, defaultDays int) (string, string, error) {
	end := s.today()
	if to != "" {
		t, err := time.ParseInLocation(dateLayout, to, s.loc)
		if err != nil {
			return "", "", fmt.Errorf("invalid 'to' date %q: use YYYY-MM-DD", to)
		}
		end = t
	}
	start := end.AddDate(0, 0, -(defaultDays - 1))
	if from != "" {
		t, err := time.ParseInLocation(dateLayout, from, s.loc)
		if err != nil {
			return "", "", fmt.Errorf("invalid 'from' date %q: use YYYY-MM-DD", from)
		}
		start = t
	}
	if start.After(end) {
		return "", "", fmt.Errorf("'from' is after 'to'")
	}
	return start.Format(dateLayout), end.Format(dateLayout), nil
}

var (
	tagPattern   = regexp.MustCompile(`<[^>]*>`)
	spacePattern = regexp.MustCompile(`\s+`)
)

// plainText strips the HTML Smart School's editor stores and shortens it.
func plainText(s string, max int) string {
	s = tagPattern.ReplaceAllString(s, " ")
	r := strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'")
	s = strings.TrimSpace(spacePattern.ReplaceAllString(r.Replace(s), " "))
	if rs := []rune(s); len(rs) > max {
		s = string(rs[:max]) + "…"
	}
	return s
}

func round2(f float64) float64 {
	if f < 0 {
		return -float64(int64(-f*100+0.5)) / 100
	}
	return float64(int64(f*100+0.5)) / 100
}
