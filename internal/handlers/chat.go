package handlers

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// ChatHandler serves the HTTP chat API. Each request is answered by the
// organization RequireOrgKey resolved from its API key.
type ChatHandler struct {
	lookup ChatOrgLookup
}

func NewChatHandler(lookup ChatOrgLookup) *ChatHandler {
	return &ChatHandler{lookup: lookup}
}

type ChatRequest struct {
	Message string `json:"message" binding:"required"`
}

type ChatResponse struct {
	Reply string `json:"reply"`
}

// RegisterRoutes mounts the chat endpoint behind organization key checks.
func (h *ChatHandler) RegisterRoutes(router *gin.Engine) {
	router.POST("/api/chat", RequireOrgKey(h.lookup), h.Chat)
}

func (h *ChatHandler) Chat(c *gin.Context) {
	org, ok := chatOrgFrom(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid or missing API key"})
		return
	}

	var req ChatRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "A valid message is required",
		})
		return
	}

	message := strings.TrimSpace(req.Message)

	if message == "" || len(message) > 4000 {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "Message must contain between 1 and 4000 characters",
		})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 120*time.Second)
	defer cancel()

	reply, err := org.Agent.Run(ctx, message)
	if err != nil {
		log.Printf("chat[%s]: agent run failed: %v", org.ID, err)
		c.JSON(http.StatusBadGateway, gin.H{
			"error": "Unable to process your request",
		})
		return
	}

	c.JSON(http.StatusOK, ChatResponse{
		Reply: reply,
	})
}
