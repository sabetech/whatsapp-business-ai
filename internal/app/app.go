// Package app builds each organization's runtime (data source, tools,
// agent, WhatsApp sender) from its configuration, and routes requests to
// the right organization.
//
// Isolation rule: an Org's tools and agent are built from that
// organization's data source only, and the organization is chosen in code
// (by WhatsApp business number or chat API key), never by the model.
package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/datasource/pbsource"
	"opk-whatsapp-ai/internal/datasource/sqlsource"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/pocketbase"
	"opk-whatsapp-ai/internal/smartschool"
	"opk-whatsapp-ai/internal/tools"
	"opk-whatsapp-ai/internal/users"
	"opk-whatsapp-ai/internal/whatsapp"
)

// Data is the part of an organization's setup that depends only on its data:
// the source, the tools over it and the business instructions.
type Data struct {
	Source datasource.Source
	Tools  []tools.Tool
	// Instructions is the business-specific part of the system prompt.
	Instructions string
	// PocketBase is set when the data source is PocketBase.
	PocketBase *pocketbase.Client
	// School is set for the "smartschool" profile; it identifies staff and
	// parents and builds each parent's tools.
	School    *smartschool.School
	Directory users.Finder
}

// smartSchoolTables are the tables staff may query with the generic tools
// when the organization lists none. Payroll, settings, logins and messages
// are left out.
var smartSchoolTables = []string{
	"students", "student_session", "classes", "sections", "class_sections", "sessions",
	"subjects", "subject_groups", "subject_group_subjects", "subject_timetable", "class_teacher",
	"student_attendences", "attendence_type", "student_applyleave",
	"fee_groups", "feetype", "fee_session_groups", "fee_groups_feetype", "student_fees_master",
	"exam_groups", "exam_group_class_batch_exams", "exam_group_class_batch_exam_students",
	"exam_group_class_batch_exam_subjects", "exam_group_exam_results", "grades",
	"homework", "homework_evaluation", "submit_assignment",
	"events", "annual_calendar", "holiday_type", "send_notification",
}

// BuildData connects to the organization's data source and selects its
// tools.
func BuildData(ctx context.Context, oc config.OrgConfig) (*Data, error) {
	allowed := oc.AllowedCollections
	if oc.Profile == "smartschool" && len(allowed) == 0 {
		allowed = smartSchoolTables
	}
	access := datasource.NewAccess(allowed, oc.DeniedCollections)

	var (
		data = &Data{}
		env  *tools.Env
	)

	switch oc.DataSource {
	case "pocketbase":
		pb := pocketbase.NewClient(oc.PocketBaseURL)
		if err := pb.Authenticate(ctx, oc.PocketBaseEmail, oc.PocketBasePassword); err != nil {
			return nil, err
		}
		src := pbsource.New(pb, access, oc.Location)
		data.Source = src
		data.PocketBase = pb
		env = tools.NewEnv(src, access, oc.Location)
		data.Directory = users.NewDirectory(pb, oc.DefaultCountryCode)
	case "mysql":
		db, err := sqlsource.Open(ctx, sqlsource.Options{
			Host:     oc.MySQLHost,
			Port:     oc.MySQLPort,
			Database: oc.MySQLDatabase,
			User:     oc.MySQLUser,
			Password: oc.MySQLPassword,
			TLS:      oc.MySQLTLS,
		})
		if err != nil {
			return nil, err
		}
		src := sqlsource.New(db, oc.MySQLDatabase, access, oc.Location)
		data.Source = src
		env = tools.NewEnv(src, access, oc.Location)
	default:
		return nil, fmt.Errorf("unsupported data source %q", oc.DataSource)
	}

	data.Tools = tools.Generic(env)
	instructions := ""

	switch oc.Profile {
	case "opk":
		opk, err := tools.OPKReports(env)
		if err != nil {
			return nil, err
		}
		data.Tools = append(data.Tools, opk...)
		instructions = tools.OPKInstructions
	case "smartschool":
		src, ok := data.Source.(*sqlsource.Source)
		if !ok {
			return nil, fmt.Errorf("the smartschool profile needs a mysql data source")
		}
		data.School = smartschool.New(src.DB(), oc.Location)
		data.Directory = smartschool.NewDirectory(src.DB(), oc.DefaultCountryCode, oc.StaffRoles)
		data.Tools = append(data.Tools, data.School.StaffTools()...)
		instructions = smartschool.StaffInstructions
	case "":
	default:
		return nil, fmt.Errorf("unknown profile %q", oc.Profile)
	}

	data.Instructions = joinNonEmpty(instructions, data.Source.Notes())
	return data, nil
}

// Org is one organization's runtime.
type Org struct {
	ID   string
	Name string

	Source datasource.Source
	// Agent answers the chat API and, outside schools, every WhatsApp user.
	// For a school it is the staff agent.
	Agent *agent.Agent
	// Users finds the organization's users by phone number; nil when the
	// data source has no user directory yet.
	Users users.Finder
	// WhatsApp sends from the organization's own business number; nil when
	// the organization has no WhatsApp number.
	WhatsApp      *whatsapp.Client
	PhoneNumberID string

	ChatAPIKey string

	// For schools: parents get an agent of their own, built per message.
	school    *smartschool.School
	llmClient *llm.Client
	loc       *time.Location
	currency  string
}

// AgentFor returns the agent that answers u. A school parent gets an agent
// whose only tools read their own children, built fresh for the message;
// school staff get the staff agent; anyone else in a school is refused.
func (o *Org) AgentFor(u *users.User) (*agent.Agent, error) {
	if o.school == nil {
		return o.Agent, nil
	}
	switch u.Kind {
	case users.KindStaff:
		return o.Agent, nil
	case users.KindParent:
		if len(u.StudentIDs) == 0 {
			return nil, users.ErrNotPermitted
		}
		registry := tools.NewRegistry()
		for _, t := range o.school.ParentTools(u.StudentIDs) {
			if err := registry.Register(t); err != nil {
				return nil, err
			}
		}
		return agent.NewWithCore(o.llmClient, registry, o.loc, o.currency, smartschool.ParentCorePrompt, ""), nil
	}
	return nil, users.ErrNotPermitted
}

// BuildOrg builds an organization's runtime. llmClient is shared by all
// organizations; apiVersion is the WhatsApp Graph API version.
func BuildOrg(ctx context.Context, oc config.OrgConfig, llmClient *llm.Client, apiVersion string) (*Org, error) {
	data, err := BuildData(ctx, oc)
	if err != nil {
		return nil, fmt.Errorf("organization %q: %w", oc.ID, err)
	}

	registry := tools.NewRegistry()
	for _, t := range data.Tools {
		if err := registry.Register(t); err != nil {
			return nil, fmt.Errorf("organization %q: register tool: %w", oc.ID, err)
		}
	}

	org := &Org{
		ID:         oc.ID,
		Name:       oc.Name,
		Source:     data.Source,
		Agent:      agent.New(llmClient, registry, oc.Location, oc.Currency, data.Instructions),
		ChatAPIKey: oc.ChatAPIKey,
		Users:      data.Directory,
		school:     data.School,
		llmClient:  llmClient,
		loc:        oc.Location,
		currency:   oc.Currency,
	}

	if oc.HasWhatsApp() {
		if org.Users == nil {
			return nil, fmt.Errorf("organization %q: WhatsApp sender lookup is not yet available for the %s data source", oc.ID, data.Source.Kind())
		}
		org.PhoneNumberID = oc.WhatsAppPhoneNumberID
		org.WhatsApp = whatsapp.NewClient(oc.WhatsAppAccessToken, oc.WhatsAppPhoneNumberID, apiVersion)
	}

	return org, nil
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}
