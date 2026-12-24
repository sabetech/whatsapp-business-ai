package handlers

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
)

// Runner answers a message from the HTTP API.
type Runner interface {
	RunForCaller(ctx context.Context, message string, caller agent.Caller) (string, error)
}

// ChatOrg is what the chat API needs from one organization.
type ChatOrg struct {
	ID    string
	Agent Runner
}

// ChatOrgLookup returns the organization whose chat API key is apiKey. It
// must compare keys in constant time.
type ChatOrgLookup func(apiKey string) (ChatOrg, bool)

const chatOrgKey = "chat_org"

// RequireOrgKey rejects requests that do not send
// "Authorization: Bearer <key>" with a key belonging to an organization, and
// stores that organization for the handler. The key alone decides the
// organization, so a caller can only ever reach its own organization's data.
func RequireOrgKey(lookup ChatOrgLookup) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		token = strings.TrimSpace(token)

		var org ChatOrg
		if ok && token != "" {
			org, ok = lookup(token)
		}
		if !ok || token == "" {
			c.Header("WWW-Authenticate", `Bearer realm="api"`)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Invalid or missing API key",
			})
			return
		}

		c.Set(chatOrgKey, org)
		c.Next()
	}
}

// chatOrgFrom returns the organization RequireOrgKey stored.
func chatOrgFrom(c *gin.Context) (ChatOrg, bool) {
	v, ok := c.Get(chatOrgKey)
	if !ok {
		return ChatOrg{}, false
	}
	org, ok := v.(ChatOrg)
	return org, ok
}
