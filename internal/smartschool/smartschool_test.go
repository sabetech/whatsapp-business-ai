package smartschool

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/datasource/sqlsource"
	"opk-whatsapp-ai/internal/testmysql"
	"opk-whatsapp-ai/internal/tools"
	"opk-whatsapp-ai/internal/users"
)

// These tests load the school's real schema (kept out of git) into a
// temporary database and seed made-up rows. Run them with
//
//	MYSQL_TEST_ADDR=127.0.0.1:3306 go test ./internal/smartschool/
//
// SMARTSCHOOL_SCHEMA overrides the schema file path.
func schemaPath() string {
	if p := os.Getenv("SMARTSCHOOL_SCHEMA"); p != "" {
		return p
	}
	return "../../data/u410644378_smartschooltns.sql"
}

const seed = `
INSERT INTO sessions (id, session, is_active) VALUES (1, '2025-26', 'no'), (2, '2026-27', 'yes');
INSERT INTO sch_settings (id, name, session_id) VALUES (1, 'Test School', 2);
INSERT INTO classes (id, class) VALUES (1, 'JHS 1');
INSERT INTO sections (id, section) VALUES (1, 'A'), (2, 'B');

-- Mensah family: Ama (guardian phone) and Kofi (father phone, other format).
-- Old Mensah child is inactive. Boateng family is another parent.
INSERT INTO students (id, parent_id, admission_no, firstname, lastname, guardian_phone, guardian_name, father_phone, father_name, mother_phone, is_active) VALUES
 (1, 0, 'A001', 'Ama',  'Mensah',  '024 123-4567',  'Akosua Mensah', NULL, NULL, NULL, 'yes'),
 (2, 0, 'A002', 'Kofi', 'Mensah',  '0200000000',    'Someone Else', '+233241234567', 'Kwesi Mensah', NULL, 'yes'),
 (3, 0, 'A003', 'Yaw',  'Boateng', '0209999999',    'Abena Boateng', NULL, NULL, NULL, 'yes'),
 (4, 0, 'A004', 'Old',  'Mensah',  '0241234567',    'Akosua Mensah', NULL, NULL, NULL, 'no');
INSERT INTO student_session (id, session_id, student_id, class_id, section_id, is_active) VALUES
 (9, 1, 1, 1, 1, 'no'), (10, 2, 1, 1, 1, 'yes'), (11, 2, 2, 1, 2, 'yes'), (12, 2, 3, 1, 1, 'yes');

INSERT INTO roles (id, name) VALUES (1, 'Teacher'), (2, 'Driver');
INSERT INTO staff (id, employee_id, name, surname, contact_no, is_active) VALUES
 (1, 'E1', 'Esi', 'Owusu', '055 111 2222', 1), (2, 'E2', 'Kwame', 'Asante', '0553334444', 1), (3, 'E3', 'Gone', 'Away', '0557778888', 0);
INSERT INTO staff_roles (id, role_id, staff_id) VALUES (1, 1, 1), (2, 2, 2), (3, 1, 3);

INSERT INTO attendence_type (id, type, key_value) VALUES (1, 'Present', 'P'), (2, 'Absent', 'A'), (3, 'Late', 'L');
INSERT INTO student_attendences (id, student_session_id, date, attendence_type_id, remark) VALUES
 (1, 10, '2026-12-08', 1, ''), (2, 10, '2026-12-09', 2, 'sick'), (3, 10, '2026-12-10', 3, ''),
 (4, 10, '2026-12-11', 1, ''), (5, 9, '2026-12-11', 2, 'old session row'), (6, 12, '2026-12-11', 2, 'other child');

INSERT INTO fee_groups (id, name) VALUES (1, 'Term 1');
INSERT INTO feetype (id, type, code) VALUES (1, 'Tuition', 'TU'), (2, 'PTA Levy', 'PTA');
INSERT INTO fee_session_groups (id, fee_groups_id, session_id) VALUES (1, 1, 2);
INSERT INTO fee_groups_feetype (id, fee_session_group_id, fee_groups_id, feetype_id, session_id, amount, due_date) VALUES
 (1, 1, 1, 1, 2, 1000.00, '2026-09-30'), (2, 1, 1, 2, 2, 100.00, '2027-01-31');
INSERT INTO student_fees_master (id, is_system, student_session_id, fee_session_group_id, amount) VALUES (1, 0, 10, 1, 0), (2, 0, 12, 1, 0);
INSERT INTO transport_feemaster (id, session_id, month, due_date) VALUES (1, 2, 'September', '2026-09-10');
INSERT INTO route_pickup_point (id, session_id, fees) VALUES (1, 2, 200);
INSERT INTO student_transport_fees (id, transport_feemaster_id, student_session_id, route_pickup_point_id) VALUES (1, 1, 10, 1);
INSERT INTO student_fees_deposite (id, student_fees_master_id, fee_groups_feetype_id, student_transport_fee_id, amount_detail) VALUES
 (1, 1, 1, NULL, '{"1":{"amount":"600.00","amount_discount":"50","amount_fine":"0","date":"2026-09-15","payment_mode":"Cash"}}'),
 (2, NULL, NULL, 1, '{"2":{"amount":200,"amount_discount":0,"amount_fine":0,"date":"2026-09-09","payment_mode":"Cash"}}'),
 (3, 2, 1, NULL, '{"3":{"amount":"1000","date":"2026-09-01"}}');

INSERT INTO exam_groups (id, name, exam_type) VALUES (1, 'Terminal', 'basic_system');
INSERT INTO exam_group_class_batch_exams (id, exam, session_id, exam_group_id, is_publish, is_rank_generated, date_from) VALUES
 (1, 'Mid Term', 2, 1, 1, 1, '2026-10-20'), (2, 'End of Term', 2, 1, 0, 0, '2026-12-01');
INSERT INTO subjects (id, name, code) VALUES (1, 'Mathematics', 'MAT'), (2, 'English', 'ENG');
INSERT INTO exam_group_class_batch_exam_subjects (id, exam_group_class_batch_exams_id, subject_id, max_marks, min_marks) VALUES
 (1, 1, 1, 100, 40), (2, 1, 2, 100, 40), (3, 2, 1, 100, 40);
INSERT INTO exam_group_class_batch_exam_students (id, exam_group_class_batch_exam_id, student_id, student_session_id, ` + "`rank`" + `, teacher_remark) VALUES
 (1, 1, 1, 10, 3, '<p>Good effort</p>'), (2, 2, 1, 10, 1, '');
INSERT INTO exam_group_exam_results (id, exam_group_class_batch_exam_student_id, exam_group_class_batch_exam_subject_id, exam_group_student_id, attendence, get_marks) VALUES
 (1, 1, 1, 0, 'present', 75), (2, 1, 2, 0, 'present', 35), (3, 2, 3, 0, 'present', 99);
INSERT INTO grades (id, exam_type, name, mark_from, mark_upto) VALUES
 (1, 'basic_system', 'A', 70, 100), (2, 'basic_system', 'C', 40, 69.99), (3, 'basic_system', 'F', 0, 39.99);

INSERT INTO homework (id, class_id, section_id, session_id, subject_id, homework_date, submit_date, description) VALUES
 (1, 1, 1, 2, 1, '2026-12-10', '2026-12-17', '<p>Exercise 4&nbsp;page 20</p>'),
 (2, 1, 2, 2, 2, '2026-12-10', '2026-12-17', 'Section B only'),
 (3, 1, 1, 2, 2, '2026-12-01', '2026-12-05', 'Essay on my village');
INSERT INTO submit_assignment (id, homework_id, student_id) VALUES (1, 1, 1);
`

type fixture struct {
	school *School
	dir    *Directory
	dbName string
}

func newFixture(t *testing.T, staffRoles ...string) fixture {
	t.Helper()
	tdb := testmysql.New(t)
	tdb.LoadDump(t, schemaPath())
	tdb.Exec(t, seed)

	db, err := sqlsource.Open(context.Background(), sqlsource.Options{
		Host: tdb.Host, Port: tdb.Port, Database: tdb.Name, User: tdb.User, Password: tdb.Password,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	s := New(db, time.UTC)
	s.now = func() time.Time { return time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC) }
	return fixture{school: s, dir: NewDirectory(db, "233", staffRoles), dbName: tdb.Name}
}

func run(t *testing.T, ts []tools.Tool, name, args string) (map[string]any, error) {
	t.Helper()
	for _, tool := range ts {
		if tool.Definition.Function.Name != name {
			continue
		}
		out, err := tool.Handler(context.Background(), json.RawMessage(args))
		if err != nil {
			return nil, err
		}
		// Round-trip through JSON, as the model sees it.
		b, _ := json.Marshal(out)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m, nil
	}
	t.Fatalf("no tool %q", name)
	return nil, nil
}

func TestDirectory(t *testing.T) {
	f := newFixture(t, "Teacher")
	ctx := context.Background()

	u, err := f.dir.FindByPhone(ctx, "233241234567")
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || u.Kind != users.KindParent || len(u.StudentIDs) != 2 || u.StudentIDs[0] != 1 || u.StudentIDs[1] != 2 {
		t.Fatalf("Mensah parent = %+v (want children 1 and 2, not the inactive 4)", u)
	}
	if u.Name != "Akosua Mensah" {
		t.Errorf("parent name = %q", u.Name)
	}

	if u, _ := f.dir.FindByPhone(ctx, "233209999999"); u == nil || len(u.StudentIDs) != 1 || u.StudentIDs[0] != 3 {
		t.Errorf("Boateng parent = %+v", u)
	}

	if u, _ := f.dir.FindByPhone(ctx, "233551112222"); u == nil || u.Kind != users.KindStaff || u.Role != "Teacher" || u.Name != "Esi Owusu" {
		t.Errorf("teacher = %+v", u)
	}
	for _, n := range []string{"233553334444" /* driver: role not allowed */, "233557778888" /* inactive */, "233270000000" /* unknown */} {
		if u, err := f.dir.FindByPhone(ctx, n); u != nil || err != nil {
			t.Errorf("%s = %+v, %v; want not found", n, u, err)
		}
	}
}

func TestDirectoryNoStaffRoles(t *testing.T) {
	f := newFixture(t)
	if u, _ := f.dir.FindByPhone(context.Background(), "233551112222"); u != nil {
		t.Errorf("staff served with no staff_roles configured: %+v", u)
	}
}

func TestParentCannotReadOtherChildren(t *testing.T) {
	f := newFixture(t)
	parent := f.school.ParentTools([]int64{1, 2})

	for _, name := range []string{"student_attendance", "student_fees", "student_exam_results", "student_homework"} {
		_, err := run(t, parent, name, `{"student_id": 3}`)
		if err == nil || !strings.Contains(err.Error(), "not one of this parent's children") {
			t.Errorf("%s for another family's child: %v", name, err)
		}
		// Two children and none named: must ask which.
		if _, err := run(t, parent, name, `{}`); err == nil {
			t.Errorf("%s without student_id for a two-child parent was answered", name)
		}
	}

	res, err := run(t, parent, "list_my_children", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	kids := res["children"].([]any)
	if len(kids) != 2 || kids[0].(map[string]any)["class"] != "JHS 1 A" || kids[1].(map[string]any)["class"] != "JHS 1 B" {
		t.Errorf("children = %v", kids)
	}

	// A one-child parent may omit student_id.
	if _, err := run(t, f.school.ParentTools([]int64{3}), "student_fees", `{}`); err != nil {
		t.Errorf("only child: %v", err)
	}
}

func TestAttendance(t *testing.T) {
	f := newFixture(t)
	res, err := run(t, f.school.ParentTools([]int64{1}), "student_attendance", `{"from": "2026-12-01", "to": "2026-12-15"}`)
	if err != nil {
		t.Fatal(err)
	}
	by := res["by_status"].(map[string]any)
	if res["days_recorded"] != 4.0 || by["Present"] != 2.0 || by["Absent"] != 1.0 || by["Late"] != 1.0 {
		t.Errorf("attendance = %v (old-session and other-child rows must not count)", res)
	}
	np := res["not_present_days"].([]any)
	if len(np) != 2 || np[0].(map[string]any)["remark"] != "sick" {
		t.Errorf("not present = %v", np)
	}
}

func TestFees(t *testing.T) {
	f := newFixture(t)
	res, err := run(t, f.school.ParentTools([]int64{1}), "student_fees", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	tot := res["totals"].(map[string]any)
	// Tuition 1000 (600 paid, 50 discount, overdue), PTA 100 (unpaid, not
	// yet due), transport 200 (paid). Another child's payment must not count.
	if tot["amount"] != 1300.0 || tot["paid"] != 800.0 || tot["discount"] != 50.0 || tot["balance"] != 450.0 || tot["overdue"] != 350.0 {
		t.Errorf("totals = %v", tot)
	}
	status := map[string]string{}
	for _, it := range res["fees"].([]any) {
		m := it.(map[string]any)
		status[m["fee"].(string)] = m["status"].(string)
	}
	if status["Tuition"] != "overdue" || status["PTA Levy"] != "unpaid" || status["Transport September"] != "paid" {
		t.Errorf("statuses = %v", status)
	}
}

func TestResultsOnlyPublished(t *testing.T) {
	f := newFixture(t)
	res, err := run(t, f.school.ParentTools([]int64{1}), "student_exam_results", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	exams := res["exams"].([]any)
	if len(exams) != 1 {
		t.Fatalf("exams = %v (the unpublished End of Term must be hidden)", exams)
	}
	x := exams[0].(map[string]any)
	if x["exam"] != "Mid Term" || x["percentage"] != 55.0 || x["overall_grade"] != "C" || x["rank"] != 3.0 ||
		x["teacher_remark"] != "Good effort" || x["subjects_below_pass_mark"] != 1.0 {
		t.Errorf("exam = %v", x)
	}
	grades := map[string]any{}
	for _, sub := range x["subjects"].([]any) {
		m := sub.(map[string]any)
		grades[m["subject"].(string)] = m["grade"]
	}
	if grades["Mathematics"] != "A" || grades["English"] != "F" {
		t.Errorf("subject grades = %v", grades)
	}
}

func TestHomework(t *testing.T) {
	f := newFixture(t)
	res, err := run(t, f.school.ParentTools([]int64{1}), "student_homework", `{"from": "2026-11-25"}`)
	if err != nil {
		t.Fatal(err)
	}
	hw := res["homework"].([]any)
	if len(hw) != 2 {
		t.Fatalf("homework = %v (section B's homework must not show)", hw)
	}
	recent, old := hw[0].(map[string]any), hw[1].(map[string]any)
	if recent["task"] != "Exercise 4 page 20" || recent["submitted"] != true || old["overdue"] != true {
		t.Errorf("homework = %v", hw)
	}

	res, _ = run(t, f.school.ParentTools([]int64{1}), "student_homework", `{"pending_only": true, "from": "2026-11-25"}`)
	if hw := res["homework"].([]any); len(hw) != 0 {
		t.Errorf("pending = %v", hw)
	}
}

func TestStaffFindAndReadAnyStudent(t *testing.T) {
	f := newFixture(t)
	staff := f.school.StaffTools()

	res, err := run(t, staff, "find_student", `{"query": "Mensah"}`)
	if err != nil {
		t.Fatal(err)
	}
	if found := res["students"].([]any); len(found) != 2 {
		t.Errorf("find Mensah = %v (inactive student must not show)", found)
	}
	res, _ = run(t, staff, "find_student", `{"query": "A003"}`)
	if found := res["students"].([]any); len(found) != 1 {
		t.Errorf("find by admission no = %v", found)
	}
	if _, err := run(t, staff, "student_fees", `{"student_id": 3}`); err != nil {
		t.Errorf("staff reading any student: %v", err)
	}
}

// Staff ask school-wide questions with the generic tools over the real
// schema, following foreign keys; tables outside the allowlist stay closed.
func TestStaffGenericQueryOnSchoolSchema(t *testing.T) {
	f := newFixture(t)
	access := datasource.NewAccess([]string{"student_attendences", "attendence_type", "student_session", "classes", "sections", "students"}, nil)
	src := sqlsource.New(f.school.db, f.dbName, access, time.UTC)
	ctx := context.Background()

	res, err := src.Aggregate(ctx, datasource.AggQuery{
		Collection: "student_attendences",
		Where: datasource.Filter{
			datasource.Eq("date", "2026-12-11"),
			datasource.Eq("student_session_id.session_id", 2.0),
		},
		GroupBy: []string{"student_session_id.class_id.class", "attendence_type_id.type"},
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]any{}
	for _, g := range res.Groups {
		counts[g["group"].(map[string]any)["attendence_type_id.type"].(string)] = g["count"]
	}
	if counts["Present"] != 1 || counts["Absent"] != 1 || len(counts) != 2 {
		t.Errorf("attendance on 2026-12-11 by type = %v", counts)
	}

	page, err := src.Find(ctx, datasource.Query{Collection: "students", Fields: []string{"firstname", "guardian_phone"}, PerPage: 1})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("students: %v %v", page, err)
	}
	if _, err := src.Find(ctx, datasource.Query{Collection: "users"}); err == nil {
		t.Error("users table (logins) readable")
	}
	if _, err := src.Find(ctx, datasource.Query{Collection: "students", Fields: []string{"adhar_no"}}); err == nil {
		t.Error("national ID column readable")
	}
}

func TestFeeBalances(t *testing.T) {
	f := newFixture(t)
	staff := f.school.StaffTools()

	res, err := run(t, staff, "fee_balances", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	// Ama: 1300 due, 800 paid, 50 discount, 450 owed (350 overdue). Yaw:
	// 1100 due, 1000 paid, 100 owed (not yet due). Kofi: no fees. The
	// inactive student and last session's enrolment don't count.
	tot := res["totals"].(map[string]any)
	if tot["students"] != 3.0 || tot["students_owing"] != 2.0 || tot["amount"] != 2400.0 || tot["paid"] != 1800.0 ||
		tot["discount"] != 50.0 || tot["balance"] != 550.0 || tot["overdue"] != 350.0 {
		t.Errorf("totals = %v", tot)
	}
	list := res["students"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["name"] != "Ama Mensah" || list[0].(map[string]any)["balance"] != 450.0 ||
		list[1].(map[string]any)["name"] != "Yaw Boateng" || list[1].(map[string]any)["balance"] != 100.0 {
		t.Errorf("students = %v", list)
	}
	classes := res["by_class"].([]any)
	if len(classes) != 2 {
		t.Fatalf("by_class = %v", classes)
	}
	if a := classes[0].(map[string]any); a["class"] != "JHS 1 A" || a["students"] != 2.0 || a["students_owing"] != 2.0 || a["balance"] != 550.0 {
		t.Errorf("JHS 1 A = %v", a)
	}

	// The per-student tool agrees.
	one, _ := run(t, staff, "student_fees", `{"student_id": 3}`)
	if one["totals"].(map[string]any)["balance"] != 100.0 {
		t.Errorf("student_fees for Yaw = %v", one["totals"])
	}

	res, _ = run(t, staff, "fee_balances", `{"overdue_only": true}`)
	if list := res["students"].([]any); len(list) != 1 || list[0].(map[string]any)["name"] != "Ama Mensah" {
		t.Errorf("overdue only = %v", list)
	}

	res, _ = run(t, staff, "fee_balances", `{"class": " jhs 1 ", "section": "b"}`)
	if tot := res["totals"].(map[string]any); tot["students"] != 1.0 || tot["balance"] != 0.0 || len(res["students"].([]any)) != 0 {
		t.Errorf("JHS 1 B = %v", res)
	}

	res, _ = run(t, staff, "fee_balances", `{"limit": 1}`)
	if len(res["students"].([]any)) != 1 || res["note"] == nil {
		t.Errorf("limit 1 = %v", res)
	}

	if _, err := run(t, staff, "fee_balances", `{"class": "Form 9"}`); err == nil || !strings.Contains(err.Error(), "JHS 1") {
		t.Errorf("unknown class: %v (should list the school's classes)", err)
	}
	if _, err := run(t, staff, "fee_balances", `{"section": "A"}`); err == nil {
		t.Error("section without class was accepted")
	}

	// Parents never get it.
	for _, tool := range f.school.ParentTools([]int64{1}) {
		if tool.Definition.Function.Name == "fee_balances" {
			t.Fatal("parents have fee_balances")
		}
	}
}
