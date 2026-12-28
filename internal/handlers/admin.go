package handlers

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/billing"
	"opk-whatsapp-ai/internal/monitor"
)

//go:embed admin.html
var adminPage []byte

// AdminOrg is one configured organization as the dashboard shows it.
type AdminOrg struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Profile       string   `json:"profile"`
	Source        string   `json:"source"`
	Up            bool     `json:"up"`
	Since         int64    `json:"since,omitempty"` // unix ms
	LastError     string   `json:"last_error,omitempty"`
	LastErrorAt   int64    `json:"last_error_at,omitempty"`
	LastCheck     int64    `json:"last_check,omitempty"`
	WhatsApp      bool     `json:"whatsapp"`
	PhoneNumberID string   `json:"phone_number_id,omitempty"`
	ChatAPI       bool     `json:"chat_api"`
	Billing       bool     `json:"billing"`
	StaffRoles    []string `json:"staff_roles,omitempty"`
}

// AdminSources supply the live state the dashboard shows.
type AdminSources struct {
	Orgs   func() []AdminOrg
	System func() map[string]any
	// Billing summarizes subscriptions since a time; nil when no
	// organization charges.
	Billing func(ctx context.Context, since time.Time) ([]billing.OrgStats, error)
}

// AdminHandler serves the monitoring dashboard at /admin, behind a
// password (HTTP basic auth with any user name).
type AdminHandler struct {
	tokenHash [32]byte
	monitor   *monitor.Monitor
	src       AdminSources
}

// NewAdminHandler creates the dashboard. token is the password.
func NewAdminHandler(token string, m *monitor.Monitor, src AdminSources) *AdminHandler {
	return &AdminHandler{tokenHash: sha256.Sum256([]byte(token)), monitor: m, src: src}
}

func (h *AdminHandler) RegisterRoutes(router *gin.Engine) {
	g := router.Group("/admin", h.auth)
	g.GET("", h.page)
	g.GET("/", h.page)
	g.GET("/api/overview", h.overview)
}

func (h *AdminHandler) auth(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Frame-Options", "DENY")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")

	_, pass, ok := c.Request.BasicAuth()
	got := sha256.Sum256([]byte(pass))
	if !ok || subtle.ConstantTimeCompare(got[:], h.tokenHash[:]) != 1 {
		if ok {
			log.Printf("admin: wrong password from %s", c.ClientIP())
			time.Sleep(time.Second) // slow down guessing
		}
		c.Header("WWW-Authenticate", `Basic realm="assistant dashboard", charset="UTF-8"`)
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	c.Next()
}

func (h *AdminHandler) page(c *gin.Context) {
	c.Header("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:")
	c.Data(http.StatusOK, "text/html; charset=utf-8", adminPage)
}

func (h *AdminHandler) overview(c *gin.Context) {
	rangeName := c.DefaultQuery("range", "24h")
	r, ok := monitor.Ranges[rangeName]
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "range must be 1h, 24h, 7d or 30d"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()

	summary, err := h.monitor.Summarize(ctx, rangeName)
	if err != nil {
		log.Printf("admin: summarize: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read events"})
		return
	}

	out := gin.H{
		"generated": time.Now().UnixMilli(),
		"orgs":      h.src.Orgs(),
		"system":    h.src.System(),
		"summary":   summary,
	}
	if h.src.Billing != nil {
		stats, err := h.src.Billing(ctx, time.Now().Add(-r.Span))
		if err != nil {
			log.Printf("admin: billing stats: %v", err)
		} else {
			out["billing"] = stats
		}
	}
	c.JSON(http.StatusOK, out)
}
