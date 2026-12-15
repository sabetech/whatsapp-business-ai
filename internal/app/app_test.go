package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/smartschool"
	"opk-whatsapp-ai/internal/testmysql"
	"opk-whatsapp-ai/internal/tools"
	"opk-whatsapp-ai/internal/users"
)

func TestAgentForSchool(t *testing.T) {
	staffAgent := agent.New(nil, tools.NewRegistry(), time.UTC, "", "")
	org := readyOrg("school", &runtime{agent: staffAgent, school: smartschool.New(nil, time.UTC)})

	if a, err := org.AgentFor(&users.User{Kind: users.KindStaff}); err != nil || a != staffAgent {
		t.Errorf("staff: %v %v", a, err)
	}

	a, err := org.AgentFor(&users.User{Kind: users.KindParent, StudentIDs: []int64{7}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"list_my_children", "student_attendance", "student_exam_results", "student_fees", "student_homework"}
	if got := a.ToolNames(); !slices.Equal(got, want) {
		t.Errorf("parent tools = %v, want only %v", got, want)
	}

	for _, u := range []*users.User{
		{Kind: users.KindParent}, // no children
		{Kind: ""},               // not staff or parent
	} {
		if _, err := org.AgentFor(u); !errors.Is(err, users.ErrNotPermitted) {
			t.Errorf("%+v: err = %v, want ErrNotPermitted", u, err)
		}
	}
}

func TestAgentForOtherOrgs(t *testing.T) {
	a := agent.New(nil, tools.NewRegistry(), time.UTC, "", "")
	org := readyOrg("opk", &runtime{agent: a})
	if got, err := org.AgentFor(&users.User{Role: "sales_manager"}); err != nil || got != a {
		t.Errorf("OPK user: %v %v", got, err)
	}
}

func TestBuildSchoolOrg(t *testing.T) {
	tdb := testmysql.New(t)
	tdb.LoadDump(t, "../../data/u410644378_smartschooltns.sql")
	tdb.Exec(t, `INSERT INTO sessions (id, session) VALUES (1, '2026-27');
		INSERT INTO sch_settings (id, session_id) VALUES (1, 1);`)

	org, err := NewOrg(config.OrgConfig{
		ID: "school", Profile: "smartschool", DataSource: "mysql",
		MySQLHost: tdb.Host, MySQLPort: tdb.Port, MySQLDatabase: tdb.Name, MySQLUser: tdb.User, MySQLPassword: tdb.Password,
		StaffRoles: []string{"Teacher"}, Location: time.UTC, DefaultCountryCode: "233",
		WhatsAppPhoneNumberID: "222", WhatsAppAccessToken: "tok",
	}, nil, "v24.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := org.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	src, err := org.Source()
	if err != nil || org.WhatsApp == nil || src.Kind() != "mysql" || org.rt.Load().users == nil {
		t.Fatalf("org = %+v, source err %v", org, err)
	}
	staff, err := org.Agent()
	if err != nil {
		t.Fatal(err)
	}
	staffTools := staff.ToolNames()
	for _, want := range []string{"find_student", "student_fees", "search_records", "aggregate_records"} {
		if !slices.Contains(staffTools, want) {
			t.Errorf("staff agent lacks %s: %v", want, staffTools)
		}
	}
	if slices.Contains(staffTools, "list_my_children") {
		t.Error("staff agent has the parent tool")
	}

	// The default allowlist applies: logins and payroll are closed.
	cols, err := src.Collections(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.Name == "users" || c.Name == "staff_payroll" || c.Name == "sms_config" {
			t.Errorf("%s readable by staff tools", c.Name)
		}
	}
}

func TestExampleOrgsFileIsValid(t *testing.T) {
	_, err := config.LoadOrgsFile("../../orgs.example.json", func(k string) (string, bool) { return "value-of-" + k, true })
	if err != nil {
		t.Fatal(err)
	}
}
