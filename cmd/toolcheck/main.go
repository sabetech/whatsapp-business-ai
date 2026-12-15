// Command toolcheck runs agent tools directly against the configured data
// source, without the LLM, for development and debugging.
//
//	go run ./cmd/toolcheck                      # list tools
//	go run ./cmd/toolcheck sales_summary '{"group_by":"product"}'
//	go run ./cmd/toolcheck -org opk sales_summary '{}'
//
// -org picks the organization when ORGS_FILE defines more than one.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"opk-whatsapp-ai/internal/app"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/tools"
)

func main() {
	orgID := flag.String("org", "", "organization ID (required when several are configured)")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	oc, err := pickOrg(cfg.Orgs, *orgID)
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	setup, err := app.BuildData(ctx, oc)
	if err != nil {
		log.Fatal(err)
	}

	registry := tools.NewRegistry()
	for _, t := range setup.Tools {
		if err := registry.Register(t); err != nil {
			log.Fatal(err)
		}
	}

	args := flag.Args()
	if len(args) < 1 {
		for _, d := range registry.Definitions() {
			fmt.Printf("%-28s %s\n", d.Function.Name, d.Function.Description)
		}
		return
	}

	input := "{}"
	if len(args) > 1 {
		input = args[1]
	}

	start := time.Now()
	result, err := registry.Execute(ctx, args[0], json.RawMessage(input))
	if err != nil {
		log.Fatalf("error: %v", err)
	}

	out, _ := json.MarshalIndent(result, "", "  ")
	fmt.Println(string(out))
	fmt.Fprintf(os.Stderr, "(%s)\n", time.Since(start).Round(time.Millisecond))
}

func pickOrg(orgs []config.OrgConfig, id string) (config.OrgConfig, error) {
	if id == "" {
		if len(orgs) == 1 {
			return orgs[0], nil
		}
		return config.OrgConfig{}, fmt.Errorf("several organizations configured; pass -org <id>")
	}
	for _, o := range orgs {
		if o.ID == id {
			return o, nil
		}
	}
	return config.OrgConfig{}, fmt.Errorf("unknown organization %q", id)
}
