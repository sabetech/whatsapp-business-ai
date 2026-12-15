package handlers

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// HealthOrg is one organization's data source, for health checks.
type HealthOrg struct {
	ID string
	// Kind names the data source type (pocketbase, mysql).
	Kind string
	// Check tests the data source now.
	Check func(ctx context.Context) error
}

type HealthHandler struct {
	orgs []HealthOrg
}

func NewHealthHandler(orgs []HealthOrg) *HealthHandler {
	return &HealthHandler{orgs: orgs}
}

func (h *HealthHandler) RegisterRoutes(router *gin.Engine) {
	router.GET("/health", h.Health)
	router.GET("/health/datasource", h.DataSourceHealth)
	// Older name, kept for existing monitors.
	router.GET("/health/pocketbase", h.DataSourceHealth)
}

func (h *HealthHandler) Health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"service": "opk-whatsapp-ai",
	})
}

type orgHealth struct {
	Org    string `json:"org"`
	Source string `json:"source"`
	Status string `json:"status"`
}

// DataSourceHealth checks every organization's data source in parallel. It
// answers 503 if any is unavailable. Error details go to the log only: the
// endpoint is public.
func (h *HealthHandler) DataSourceHealth(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	results := make([]orgHealth, len(h.orgs))
	var wg sync.WaitGroup
	for i, o := range h.orgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := orgHealth{Org: o.ID, Source: o.Kind, Status: "ok"}
			if err := o.Check(ctx); err != nil {
				log.Printf("health[%s]: %s unavailable: %v", o.ID, r.Source, err)
				r.Status = "unavailable"
			}
			results[i] = r
		}()
	}
	wg.Wait()

	status, code := "ok", http.StatusOK
	for _, r := range results {
		if r.Status != "ok" {
			status, code = "degraded", http.StatusServiceUnavailable
		}
	}

	c.JSON(code, gin.H{"status": status, "orgs": results})
}
