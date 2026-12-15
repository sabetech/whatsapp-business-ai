package main

import (
	"context"
	"log"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/app"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/handlers"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/tools"
	"opk-whatsapp-ai/internal/users"
	"opk-whatsapp-ai/internal/whatsapp"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Load configuration: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	setup, err := app.Build(ctx, cfg)
	if err != nil {
		log.Fatalf("Connect data source: %v", err)
	}
	log.Printf("Connected to %s data source", setup.Source.Kind())

	llmClient := llm.NewClient(cfg.OpenRouterAPIKey, cfg.OpenRouterBaseURL, cfg.OpenRouterModel)

	registry := tools.NewRegistry()
	for _, tool := range setup.Tools {
		if err := registry.Register(tool); err != nil {
			log.Fatalf("Register tool: %v", err)
		}
	}

	aiAgent := agent.New(llmClient, registry, cfg.Location, cfg.Currency, setup.Instructions)

	// Initialize Gin.
	router := gin.Default()

	handlers.NewHealthHandler(setup.Source).RegisterRoutes(router)
	handlers.NewChatHandler(aiAgent).RegisterRoutes(router, handlers.RequireAPIKey(cfg.ChatAPIKey))

	if cfg.WhatsAppEnabled {
		if setup.PocketBase == nil {
			log.Fatalf("WhatsApp sender lookup is not yet available for the %s data source", setup.Source.Kind())
		}
		handlers.NewWhatsAppHandler(
			whatsapp.NewClient(cfg.WhatsAppAccessToken, cfg.WhatsAppPhoneNumberID, cfg.WhatsAppAPIVersion),
			users.NewDirectory(setup.PocketBase, cfg.DefaultCountryCode),
			aiAgent,
			cfg.WhatsAppPhoneNumberID,
			cfg.WhatsAppVerifyToken,
			cfg.WhatsAppAppSecret,
		).RegisterRoutes(router)
		log.Println("WhatsApp webhook enabled at /webhook/whatsapp")
	} else {
		log.Println("WhatsApp not configured; webhook disabled")
	}

	log.Printf("%s server starting on port %s", cfg.AgentName, cfg.Port)

	if err := router.Run("127.0.0.1:" + cfg.Port); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
