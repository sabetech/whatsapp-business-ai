// Package app builds the data source, tools and business instructions for
// a deployment from its configuration.
package app

import (
	"context"
	"fmt"
	"strings"

	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/datasource/pbsource"
	"opk-whatsapp-ai/internal/pocketbase"
	"opk-whatsapp-ai/internal/tools"
)

// Setup is everything the server needs that depends on the business.
type Setup struct {
	Source datasource.Source
	Tools  []tools.Tool
	// Instructions is the business-specific part of the system prompt.
	Instructions string
	// PocketBase is set when the data source is PocketBase.
	PocketBase *pocketbase.Client
}

// Build connects to the configured data source and selects the tools.
func Build(ctx context.Context, cfg *config.Config) (*Setup, error) {
	access := datasource.NewAccess(cfg.AllowedCollections, cfg.DeniedCollections)

	switch cfg.DataSource {
	case "pocketbase":
		pb := pocketbase.NewClient(cfg.PocketBaseURL)
		if err := pb.Authenticate(ctx, cfg.PocketBaseEmail, cfg.PocketBasePassword); err != nil {
			return nil, err
		}
		src := pbsource.New(pb, access, cfg.Location)
		env := tools.NewEnv(src, access, cfg.Location)

		// The PocketBase deployment is OPK; its reports and instructions
		// move to a business profile in a later step.
		opk, err := tools.OPKReports(env)
		if err != nil {
			return nil, err
		}
		return &Setup{
			Source:       src,
			Tools:        append(tools.Generic(env), opk...),
			Instructions: joinNonEmpty(tools.OPKInstructions, src.Notes()),
			PocketBase:   pb,
		}, nil
	}

	return nil, fmt.Errorf("unsupported data source %q", cfg.DataSource)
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
