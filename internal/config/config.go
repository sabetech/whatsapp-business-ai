// Package config loads the service configuration: settings shared by the
// whole service (port, LLM, the Meta app) and one OrgConfig per
// organization the service answers for.
//
// Organizations come from a JSON file named by ORGS_FILE (see orgs.go).
// Without ORGS_FILE, the older single-business environment variables
// (POCKETBASE_*, WHATSAPP_PHONE_NUMBER_ID, CHAT_API_KEY, ...) describe one
// organization, so existing deployments keep working unchanged.
package config

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config is the whole service's configuration.
type Config struct {
	// ListenHost is the address the HTTP server binds to: 127.0.0.1 behind a
	// local reverse proxy, 0.0.0.0 in a container.
	ListenHost string
	Port       string

	OpenRouterAPIKey  string
	OpenRouterBaseURL string
	OpenRouterModel   string

	AgentName     string
	AgentLogLevel string

	// WhatsApp Cloud API settings shared by every organization: one Meta app
	// receives the webhooks for all business numbers. WhatsAppEnabled is true
	// when any organization has a WhatsApp number.
	WhatsAppEnabled     bool
	WhatsAppAppSecret   string
	WhatsAppVerifyToken string
	WhatsAppAPIVersion  string

	// Queue holds incoming WhatsApp messages until a worker answers them
	// (QUEUE): "memory" (default; one server, survives graceful restarts
	// only) or "sqs" (SQS_QUEUE_URL).
	Queue       string
	SQSQueueURL string
	// Dedupe records answered messages so none is answered twice (DEDUPE):
	// "memory" (default; one server, forgotten on restart) or "dynamodb"
	// (DEDUPE_TABLE). Use dynamodb whenever more than one server runs.
	Dedupe      string
	DedupeTable string
	// Workers is how many messages are answered at once (WORKERS).
	Workers int
	// WorkersPerOrg is how many of those one organization may use at once
	// (WORKERS_PER_ORG), so a slow organization cannot hold them all.
	// Defaults to half the workers with several organizations, all of them
	// with one.
	WorkersPerOrg int

	// BillingDB is the SQLite file holding parent subscriptions, used when
	// an organization has billing.
	BillingDB string

	// MonitorDB is the SQLite file holding message outcomes for the
	// dashboard. AdminToken is the dashboard's password; empty disables
	// the dashboard.
	MonitorDB  string
	AdminToken string

	// Orgs are the organizations this service answers for.
	Orgs []OrgConfig
}

// OrgConfig is one organization's settings, with secrets already resolved.
type OrgConfig struct {
	// ID is a short stable identifier (lowercase letters, digits, dashes),
	// used in logs and URLs.
	ID   string
	Name string

	// Profile selects the business-specific reports and instructions:
	// "opk", or empty for the generic tools only.
	Profile string

	// DataSource is the backend holding the organization's data:
	// "pocketbase" or "mysql".
	DataSource         string
	PocketBaseURL      string
	PocketBaseEmail    string
	PocketBasePassword string

	// MySQL connection, when DataSource is "mysql". Use a read-only user.
	MySQLHost     string
	MySQLPort     int
	MySQLDatabase string
	MySQLUser     string
	MySQLPassword string
	// MySQLTLS is "", "true", "skip-verify" or "preferred".
	MySQLTLS string

	// StaffRoles are the role names (profile "smartschool") whose staff may
	// use the assistant. Empty: staff are not served; parents still are.
	StaffRoles []string

	// AllowedCollections restricts which collections (tables) the agent may
	// read. Empty means every non-system collection.
	AllowedCollections []string
	// DeniedCollections are never readable.
	DeniedCollections []string

	// Currency is the currency code amounts are recorded in (e.g. GHS).
	// Optional; when empty the agent does not name a currency.
	Currency string
	// Location is the organization's timezone, used to interpret dates.
	Location *time.Location
	// DefaultCountryCode (e.g. 233) turns local phone numbers into
	// international form when matching WhatsApp senders to users.
	DefaultCountryCode string

	// ChatAPIKey authenticates this organization's callers of /api/chat
	// ("Authorization: Bearer <key>"). Empty disables the HTTP chat API for
	// the organization.
	ChatAPIKey string

	// WhatsAppPhoneNumberID is the organization's WhatsApp business number
	// (Meta's phone number ID). Empty means no WhatsApp for this
	// organization. Incoming messages are routed by this ID.
	WhatsAppPhoneNumberID string
	WhatsAppAccessToken   string

	// Billing charges the organization's parents a subscription on
	// WhatsApp. Nil: the service is free.
	Billing *BillingConfig
}

// BillingConfig is an organization's parent subscription.
type BillingConfig struct {
	// FreeDays is the free trial from a family's first message.
	FreeDays int
	Currency string
	Plans    []BillingPlan
	// MonthlyLimit caps each phone's questions per month; 0: no limit.
	MonthlyLimit      int
	PaystackSecretKey string
	// EmailDomain builds the receipt email Paystack requires.
	EmailDomain string
}

// BillingPlan is a subscription a parent can buy.
type BillingPlan struct {
	ID     string
	Label  string
	Amount float64 // in major units, e.g. 10 (GHS)
	Days   int
}

// HasWhatsApp reports whether the organization has a WhatsApp number.
func (o *OrgConfig) HasWhatsApp() bool { return o.WhatsAppPhoneNumberID != "" }

// Load reads configuration from the environment (and .env if present) and
// validates it.
func Load() (*Config, error) {
	_ = godotenv.Load()

	cfg := &Config{
		ListenHost:          getEnv("LISTEN_HOST", "127.0.0.1"),
		Port:                getEnv("PORT", "8085"),
		OpenRouterAPIKey:    getEnv("OPENROUTER_API_KEY", ""),
		OpenRouterBaseURL:   getEnv("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1"),
		OpenRouterModel:     getEnv("OPENROUTER_MODEL", ""),
		AgentName:           getEnv("AGENT_NAME", "opk-whatsapp-ai"),
		AgentLogLevel:       getEnv("AGENT_LOG_LEVEL", "info"),
		WhatsAppAppSecret:   getEnv("WHATSAPP_APP_SECRET", ""),
		WhatsAppVerifyToken: getEnv("WHATSAPP_VERIFY_TOKEN", ""),
		WhatsAppAPIVersion:  getEnv("WHATSAPP_API_VERSION", "v24.0"),
		Queue:               strings.ToLower(getEnv("QUEUE", "memory")),
		SQSQueueURL:         getEnv("SQS_QUEUE_URL", ""),
		Dedupe:              strings.ToLower(getEnv("DEDUPE", "memory")),
		DedupeTable:         getEnv("DEDUPE_TABLE", ""),
		BillingDB:           getEnv("BILLING_DB", "/data/billing.db"),
		MonitorDB:           getEnv("MONITOR_DB", "/data/monitor.db"),
		AdminToken:          getEnv("ADMIN_TOKEN", ""),
	}

	workers, err := strconv.Atoi(getEnv("WORKERS", "4"))
	if err != nil || workers < 1 || workers > 100 {
		return nil, fmt.Errorf("WORKERS must be a number from 1 to 100")
	}
	cfg.Workers = workers

	switch cfg.Queue {
	case "memory":
	case "sqs":
		if cfg.SQSQueueURL == "" {
			return nil, fmt.Errorf("missing required configuration: SQS_QUEUE_URL (QUEUE=sqs)")
		}
	default:
		return nil, fmt.Errorf("unsupported QUEUE %q: use memory or sqs", cfg.Queue)
	}

	switch cfg.Dedupe {
	case "memory":
	case "dynamodb":
		if cfg.DedupeTable == "" {
			return nil, fmt.Errorf("missing required configuration: DEDUPE_TABLE (DEDUPE=dynamodb)")
		}
	default:
		return nil, fmt.Errorf("unsupported DEDUPE %q: use memory or dynamodb", cfg.Dedupe)
	}

	required := map[string]string{
		"OPENROUTER_API_KEY": cfg.OpenRouterAPIKey,
		"OPENROUTER_MODEL":   cfg.OpenRouterModel,
	}
	if err := checkRequired(required); err != nil {
		return nil, err
	}

	// ORGS_JSON holds the same list as ORGS_FILE, inline, for platforms
	// that pass configuration as environment variables (ECS).
	path, inline := getEnv("ORGS_FILE", ""), getEnv("ORGS_JSON", "")
	switch {
	case path != "" && inline != "":
		return nil, fmt.Errorf("set ORGS_FILE or ORGS_JSON, not both")
	case path != "":
		cfg.Orgs, err = LoadOrgsFile(path, os.LookupEnv)
	case inline != "":
		cfg.Orgs, err = ParseOrgs([]byte(inline), os.LookupEnv)
		if err != nil {
			err = fmt.Errorf("ORGS_JSON: %w", err)
		}
	default:
		cfg.Orgs, err = legacyOrg()
	}
	if err != nil {
		return nil, err
	}

	cfg.WorkersPerOrg = cfg.Workers
	if len(cfg.Orgs) > 1 {
		cfg.WorkersPerOrg = max(1, cfg.Workers/2)
	}
	if v := getEnv("WORKERS_PER_ORG", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > cfg.Workers {
			return nil, fmt.Errorf("WORKERS_PER_ORG must be a number from 1 to WORKERS (%d)", cfg.Workers)
		}
		cfg.WorkersPerOrg = n
	}

	for _, o := range cfg.Orgs {
		if o.HasWhatsApp() {
			cfg.WhatsAppEnabled = true
		}
	}
	if cfg.WhatsAppEnabled {
		if err := checkRequired(map[string]string{
			"WHATSAPP_APP_SECRET":   cfg.WhatsAppAppSecret,
			"WHATSAPP_VERIFY_TOKEN": cfg.WhatsAppVerifyToken,
		}); err != nil {
			return nil, err
		}
	}

	return cfg, nil
}

// legacyOrg builds the single organization described by the older
// single-business environment variables.
func legacyOrg() ([]OrgConfig, error) {
	org := OrgConfig{
		ID:                 "default",
		Name:               getEnv("AGENT_NAME", "opk-whatsapp-ai"),
		DataSource:         strings.ToLower(getEnv("DATA_SOURCE", "pocketbase")),
		PocketBaseURL:      getEnv("POCKETBASE_URL", ""),
		PocketBaseEmail:    getEnv("POCKETBASE_EMAIL", ""),
		PocketBasePassword: getEnv("POCKETBASE_PASSWORD", ""),
		// POCKETBASE_ALLOWED_COLLECTIONS is the older name, still honoured.
		AllowedCollections:    splitList(getEnv("ALLOWED_COLLECTIONS", getEnv("POCKETBASE_ALLOWED_COLLECTIONS", ""))),
		DeniedCollections:     splitList(getEnv("DENIED_COLLECTIONS", "")),
		Currency:              strings.ToUpper(getEnv("CURRENCY", "")),
		DefaultCountryCode:    strings.TrimPrefix(getEnv("DEFAULT_COUNTRY_CODE", "233"), "+"),
		ChatAPIKey:            getEnv("CHAT_API_KEY", ""),
		WhatsAppPhoneNumberID: getEnv("WHATSAPP_PHONE_NUMBER_ID", ""),
		WhatsAppAccessToken:   getEnv("WHATSAPP_ACCESS_TOKEN", ""),
	}

	required := map[string]string{"CHAT_API_KEY": org.ChatAPIKey}

	switch org.DataSource {
	case "pocketbase":
		// The single-business PocketBase deployment is OPK.
		org.Profile = "opk"
		required["POCKETBASE_URL"] = org.PocketBaseURL
		required["POCKETBASE_EMAIL"] = org.PocketBaseEmail
		required["POCKETBASE_PASSWORD"] = org.PocketBasePassword
	default:
		return nil, fmt.Errorf("unsupported DATA_SOURCE %q: use pocketbase", org.DataSource)
	}

	// Setting either WhatsApp value turns WhatsApp on and requires both.
	if org.WhatsAppPhoneNumberID != "" || org.WhatsAppAccessToken != "" {
		required["WHATSAPP_PHONE_NUMBER_ID"] = org.WhatsAppPhoneNumberID
		required["WHATSAPP_ACCESS_TOKEN"] = org.WhatsAppAccessToken
	}

	if err := checkRequired(required); err != nil {
		return nil, err
	}

	tz := getEnv("BUSINESS_TIMEZONE", "Africa/Accra")
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid BUSINESS_TIMEZONE %q: %w", tz, err)
	}
	org.Location = loc

	return []OrgConfig{org}, nil
}

func checkRequired(values map[string]string) error {
	var missing []string
	for key, value := range values {
		if value == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("missing required configuration: %s", strings.Join(missing, ", "))
	}
	return nil
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func splitList(value string) []string {
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}
