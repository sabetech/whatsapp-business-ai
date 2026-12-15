package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/datasource"
)

type HealthHandler struct {
	source datasource.Source
}

func NewHealthHandler(source datasource.Source) *HealthHandler {
	return &HealthHandler{source: source}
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

func (h *HealthHandler) DataSourceHealth(c *gin.Context) {
	if err := h.source.Health(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"status": "unavailable",
			"source": h.source.Kind(),
			"error":  err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status": "ok",
		"source": h.source.Kind(),
	})
}
