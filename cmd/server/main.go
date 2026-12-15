package main

import (
	"context"
	"log"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/app"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/handlers"
	"opk-whatsapp-ai/internal/llm"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Load configuration: %v", err)
	}

	llmClient := llm.NewClient(cfg.OpenRouterAPIKey, cfg.OpenRouterBaseURL, cfg.OpenRouterModel)

	var orgs []*app.Org
	for _, oc := range cfg.Orgs {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		org, err := app.BuildOrg(ctx, oc, llmClient, cfg.WhatsAppAPIVersion)
		cancel()
		if err != nil {
			log.Fatalf("Set up organization: %v", err)
		}
		log.Printf("Organization %q: connected to %s data source", org.ID, org.Source.Kind())
		orgs = append(orgs, org)
	}

	registry, err := app.NewRegistry(orgs)
	if err != nil {
		log.Fatalf("Register organizations: %v", err)
	}

	router := gin.Default()

	var health []handlers.HealthOrg
	for _, o := range registry.All() {
		health = append(health, handlers.HealthOrg{ID: o.ID, Source: o.Source})
	}
	handlers.NewHealthHandler(health).RegisterRoutes(router)

	handlers.NewChatHandler(func(key string) (handlers.ChatOrg, bool) {
		o := registry.ByChatKey(key)
		if o == nil {
			return handlers.ChatOrg{}, false
		}
		return handlers.ChatOrg{ID: o.ID, Agent: o.Agent}, true
	}).RegisterRoutes(router)

	if cfg.WhatsAppEnabled {
		waOrgs := map[string]handlers.WhatsAppOrg{}
		for _, o := range registry.All() {
			if o.WhatsApp == nil {
				continue
			}
			waOrgs[o.PhoneNumberID] = handlers.WhatsAppOrg{
				ID:        o.ID,
				Messenger: o.WhatsApp,
				Users:     o.Users,
				Agent:     o.Agent,
			}
			log.Printf("Organization %q: WhatsApp number %s", o.ID, o.PhoneNumberID)
		}
		handlers.NewWhatsAppHandler(waOrgs, cfg.WhatsAppVerifyToken, cfg.WhatsAppAppSecret).RegisterRoutes(router)
		log.Println("WhatsApp webhook enabled at /webhook/whatsapp")
	} else {
		log.Println("WhatsApp not configured; webhook disabled")
	}

	log.Printf("%s server starting on port %s with %d organization(s)", cfg.AgentName, cfg.Port, len(orgs))

	if err := router.Run("127.0.0.1:" + cfg.Port); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
