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

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/datasource/pbsource"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/pocketbase"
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
}

// BuildData connects to the organization's data source and selects its
// tools.
func BuildData(ctx context.Context, oc config.OrgConfig) (*Data, error) {
	access := datasource.NewAccess(oc.AllowedCollections, oc.DeniedCollections)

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
	Agent  *agent.Agent
	// Users finds the organization's users by phone number; nil when the
	// data source has no user directory yet.
	Users *users.Directory
	// WhatsApp sends from the organization's own business number; nil when
	// the organization has no WhatsApp number.
	WhatsApp      *whatsapp.Client
	PhoneNumberID string

	ChatAPIKey string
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
	}

	if data.PocketBase != nil {
		org.Users = users.NewDirectory(data.PocketBase, oc.DefaultCountryCode)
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
