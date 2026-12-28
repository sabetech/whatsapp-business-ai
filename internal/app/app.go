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
	"log"
	"strings"
	"sync"
	"sync/atomic"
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
//
// Its routing details (business number, chat key, WhatsApp sender) come
// from configuration and are always there. Everything that needs its data
// source is set by Connect, and Monitor keeps checking the source after
// that, so one organization's outage never stops the service or the other
// organizations: while its source is down, its users get ErrUnavailable
// at once instead of waiting on timeouts.
type Org struct {
	ID   string
	Name string

	// WhatsApp sends from the organization's own business number; nil when
	// the organization has no WhatsApp number.
	WhatsApp      *whatsapp.Client
	PhoneNumberID string

	ChatAPIKey string

	cfg       config.OrgConfig
	llmClient *llm.Client

	rt        atomic.Pointer[runtime] // nil until connected
	available atomic.Bool
	firstTry  chan struct{} // closed after the first connection attempt
	firstOnce sync.Once

	statusMu sync.Mutex
	status   Status
	// onChange, if set, is told when the data source goes down or comes
	// back (for monitoring).
	onChange func(up bool, cause error)
}

// Status is an organization's data source state, for the dashboard.
type Status struct {
	// Up is true while the data source is connected and answering.
	Up bool
	// Since is when Up last changed (zero before the first attempt).
	Since time.Time
	// LastError is the latest connection or health check error, and
	// LastErrorAt when it happened.
	LastError   string
	LastErrorAt time.Time
	// LastCheck is when the data source was last tried.
	LastCheck time.Time
}

// OnStatusChange sets a function told whenever the data source goes down
// or comes back. Call it before Monitor.
func (o *Org) OnStatusChange(f func(up bool, cause error)) { o.onChange = f }

// Status returns the data source state.
func (o *Org) Status() Status {
	o.statusMu.Lock()
	defer o.statusMu.Unlock()
	return o.status
}

// Config returns the organization's settings.
func (o *Org) Config() config.OrgConfig { return o.cfg }

// noteCheck records a connection attempt or health check; changed says
// whether availability changed (or this is the first attempt).
func (o *Org) noteCheck(up bool, err error) {
	now := time.Now()
	o.statusMu.Lock()
	changed := o.status.Since.IsZero() || o.status.Up != up
	o.status.LastCheck = now
	if err != nil {
		o.status.LastError, o.status.LastErrorAt = err.Error(), now
	}
	if changed {
		o.status.Up, o.status.Since = up, now
	}
	o.statusMu.Unlock()
	if changed && o.onChange != nil {
		o.onChange(up, err)
	}
}

// runtime is the part of an organization built from its data source.
type runtime struct {
	source datasource.Source
	// agent answers the chat API and, outside schools, every WhatsApp
	// user. For a school it is the staff agent.
	agent *agent.Agent
	users users.Finder
	// For schools: parents get an agent of their own, built per message.
	school *smartschool.School
}

// NewOrg prepares an organization without contacting its data source; call
// Connect or Monitor next. It fails only on configuration mistakes.
// llmClient is shared by all organizations; apiVersion is the WhatsApp Graph
// API version.
func NewOrg(oc config.OrgConfig, llmClient *llm.Client, apiVersion string) (*Org, error) {
	org := &Org{
		ID:         oc.ID,
		Name:       oc.Name,
		ChatAPIKey: oc.ChatAPIKey,
		cfg:        oc,
		llmClient:  llmClient,
		firstTry:   make(chan struct{}),
	}
	if oc.HasWhatsApp() {
		if !hasUserDirectory(oc) {
			return nil, fmt.Errorf("organization %q: WhatsApp sender lookup is not yet available for the %s data source without a profile that has users", oc.ID, oc.DataSource)
		}
		org.PhoneNumberID = oc.WhatsAppPhoneNumberID
		org.WhatsApp = whatsapp.NewClient(oc.WhatsAppAccessToken, oc.WhatsAppPhoneNumberID, apiVersion)
	}
	return org, nil
}

// hasUserDirectory reports whether BuildData sets a Directory for oc.
func hasUserDirectory(oc config.OrgConfig) bool {
	return oc.DataSource == "pocketbase" || oc.Profile == "smartschool"
}

// SourceKind is the configured data source type (pocketbase, mysql).
func (o *Org) SourceKind() string { return o.cfg.DataSource }

// Available reports whether the data source is connected and answering.
func (o *Org) Available() bool { return o.available.Load() }

// Connect connects to the data source and builds the tools and agent. It
// may be called again after a failure.
func (o *Org) Connect(ctx context.Context) error {
	data, err := BuildData(ctx, o.cfg)
	if err != nil {
		return err
	}

	registry := tools.NewRegistry()
	for _, t := range data.Tools {
		if err := registry.Register(t); err != nil {
			return fmt.Errorf("register tool: %w", err)
		}
	}

	o.rt.Store(&runtime{
		source: data.Source,
		agent:  agent.New(o.llmClient, registry, o.cfg.Location, o.cfg.Currency, data.Instructions),
		users:  data.Directory,
		school: data.School,
	})
	o.available.Store(true)
	return nil
}

// Monitoring intervals; variables so tests can shorten them.
var (
	connectTimeout     = 15 * time.Second
	retryMin           = 5 * time.Second
	retryMax           = time.Minute
	checkInterval      = 20 * time.Second
	checkTimeout       = 5 * time.Second
	failuresToMarkDown = 2
)

// Monitor connects the organization, retrying until it succeeds, then
// checks its data source regularly: after failuresToMarkDown failed checks
// in a row the organization is marked unavailable, and the first good check
// marks it available again. It returns when ctx is done.
func (o *Org) Monitor(ctx context.Context) {
	defer o.markTried()

	for wait := retryMin; o.rt.Load() == nil; wait = min(wait*2, retryMax) {
		cctx, cancel := context.WithTimeout(ctx, connectTimeout)
		err := o.Connect(cctx)
		cancel()
		if err == nil {
			log.Printf("Organization %q: connected to %s data source", o.ID, o.SourceKind())
			o.noteCheck(true, nil)
			break
		}
		o.noteCheck(false, err)
		log.Printf("Organization %q: cannot connect to %s data source (retrying in %s): %v", o.ID, o.SourceKind(), wait, err)
		o.markTried()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	o.markTried()

	failures := 0
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		cctx, cancel := context.WithTimeout(ctx, checkTimeout)
		err := o.rt.Load().source.Health(cctx)
		cancel()
		switch {
		case err == nil:
			failures = 0
			if !o.available.Swap(true) {
				log.Printf("Organization %q: %s data source is back", o.ID, o.SourceKind())
			}
			o.noteCheck(true, nil)
		case ctx.Err() != nil:
			return
		default:
			failures++
			if failures >= failuresToMarkDown && o.available.Swap(false) {
				log.Printf("Organization %q: %s data source unavailable; answering its users with a notice until it is back: %v", o.ID, o.SourceKind(), err)
			}
			o.noteCheck(o.available.Load(), err)
		}
	}
}

func (o *Org) markTried() { o.firstOnce.Do(func() { close(o.firstTry) }) }

// FirstAttempt is closed once Monitor has tried to connect for the first
// time, whether or not it succeeded.
func (o *Org) FirstAttempt() <-chan struct{} { return o.firstTry }

// current returns the runtime if the organization is available.
func (o *Org) current() (*runtime, error) {
	rt := o.rt.Load()
	if rt == nil || !o.available.Load() {
		return nil, datasource.ErrUnavailable
	}
	return rt, nil
}

// Health checks the data source now.
func (o *Org) Health(ctx context.Context) error {
	rt := o.rt.Load()
	if rt == nil {
		return datasource.ErrUnavailable
	}
	return rt.source.Health(ctx)
}

// FindByPhone finds a user of the organization by phone number.
func (o *Org) FindByPhone(ctx context.Context, number string) (*users.User, error) {
	rt, err := o.current()
	if err != nil {
		return nil, err
	}
	if rt.users == nil {
		return nil, fmt.Errorf("organization %q has no user directory", o.ID)
	}
	return rt.users.FindByPhone(ctx, number)
}

// RunForCaller answers a chat API message with the main agent (the staff
// agent for a school), continuing caller.History.
func (o *Org) RunForCaller(ctx context.Context, message string, caller agent.Caller) (string, error) {
	rt, err := o.current()
	if err != nil {
		return "", err
	}
	return rt.agent.RunForCaller(ctx, message, caller)
}

// Agent returns the main agent (the staff agent for a school).
func (o *Org) Agent() (*agent.Agent, error) {
	rt, err := o.current()
	if err != nil {
		return nil, err
	}
	return rt.agent, nil
}

// Source returns the data source.
func (o *Org) Source() (datasource.Source, error) {
	rt, err := o.current()
	if err != nil {
		return nil, err
	}
	return rt.source, nil
}

// AgentFor returns the agent that answers u. A school parent gets an agent
// whose only tools read their own children, built fresh for the message;
// school staff get the staff agent; anyone else in a school is refused.
func (o *Org) AgentFor(u *users.User) (*agent.Agent, error) {
	rt, err := o.current()
	if err != nil {
		return nil, err
	}
	if rt.school == nil {
		return rt.agent, nil
	}
	switch u.Kind {
	case users.KindStaff:
		return rt.agent, nil
	case users.KindParent:
		if len(u.StudentIDs) == 0 {
			return nil, users.ErrNotPermitted
		}
		registry := tools.NewRegistry()
		for _, t := range rt.school.ParentTools(u.StudentIDs) {
			if err := registry.Register(t); err != nil {
				return nil, err
			}
		}
		return agent.NewWithCore(o.llmClient, registry, o.cfg.Location, o.cfg.Currency, smartschool.ParentCorePrompt, ""), nil
	}
	return nil, users.ErrNotPermitted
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
