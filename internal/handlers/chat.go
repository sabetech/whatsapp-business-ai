package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/conversation"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/monitor"
)

// ChatHandler serves the HTTP chat API. Each request is answered by the
// organization RequireOrgKey resolved from its API key.
type ChatHandler struct {
	// monitor records each request's outcome; nil records nothing.
	monitor *monitor.Monitor

	lookup        ChatOrgLookup
	conversations *conversation.Store
}

// NewChatHandler creates the chat API. A request that sends a
// conversation_id continues that conversation from conversations; nil
// answers every request on its own.
func NewChatHandler(lookup ChatOrgLookup, conversations *conversation.Store) *ChatHandler {
	return &ChatHandler{lookup: lookup, conversations: conversations}
}

type ChatRequest struct {
	Message string `json:"message" binding:"required"`
	// ConversationID, when set, continues the conversation with that id
	// (chosen by the caller, within its organization). Omitted: the
	// message is answered on its own.
	ConversationID string `json:"conversation_id"`
}

type ChatResponse struct {
	Reply          string `json:"reply"`
	ConversationID string `json:"conversation_id,omitempty"`
}

var conversationIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,100}$`)

// RegisterRoutes mounts the chat endpoint behind organization key checks.
func (h *ChatHandler) RegisterRoutes(router *gin.Engine) {
	router.POST("/api/chat", RequireOrgKey(h.lookup), h.Chat)
}

// SetMonitor records every request's outcome in m.
func (h *ChatHandler) SetMonitor(m *monitor.Monitor) { h.monitor = m }

func (h *ChatHandler) Chat(c *gin.Context) {
	org, ok := chatOrgFrom(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid or missing API key"})
		return
	}

	ctx, usage := llm.WithUsage(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	ev := monitor.Event{Time: time.Now(), Org: org.ID, Channel: "api", Role: "api"}
	defer func() {
		if ev.Outcome == "" {
			return
		}
		u := usage.Snapshot()
		ev.Duration = time.Since(ev.Time)
		ev.LLMCalls, ev.LLMFailed = u.Calls, u.FailedCalls
		ev.PromptTokens, ev.CompletionTokens, ev.Cost = u.PromptTokens, u.CompletionTokens, u.Cost
		h.monitor.Record(ev)
	}()

	var req ChatRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		ev.Outcome = monitor.BadRequest
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "A valid message is required",
		})
		return
	}

	message := strings.TrimSpace(req.Message)

	if message == "" || len(message) > 4000 {
		ev.Outcome = monitor.BadRequest
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "Message must contain between 1 and 4000 characters",
		})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 120*time.Second)
	defer cancel()

	var conv *conversation.Session
	if id := req.ConversationID; id != "" {
		if !conversationIDPattern.MatchString(id) {
			ev.Outcome = monitor.BadRequest
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "conversation_id must be 1 to 100 letters, digits or . _ : -",
			})
			return
		}
		var err error
		conv, err = h.conversations.Begin(ctx, "api\x00"+org.ID+"\x00"+id)
		if err != nil {
			ev.Outcome, ev.Error = monitor.Busy, err.Error()
			c.JSON(http.StatusConflict, gin.H{
				"error": "An earlier message in this conversation is still being answered",
			})
			return
		}
		defer conv.End()
	}

	var history []agent.Turn
	if conv != nil {
		history = conv.History()
	}
	reply, err := org.Agent.RunForCaller(ctx, message, agent.Caller{History: history})
	if errors.Is(err, datasource.ErrUnavailable) {
		log.Printf("chat[%s]: data source unavailable", org.ID)
		ev.Outcome, ev.Error = monitor.Unavailable, err.Error()
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "The organization's data is temporarily unavailable; try again shortly",
		})
		return
	}
	if err != nil {
		log.Printf("chat[%s]: agent run failed: %v", org.ID, err)
		ev.Outcome, ev.Error = monitor.AgentFailed, err.Error()
		c.JSON(http.StatusBadGateway, gin.H{
			"error": "Unable to process your request",
		})
		return
	}

	if conv != nil {
		conv.Add(message, reply)
	}
	ev.Outcome = monitor.Answered
	c.JSON(http.StatusOK, ChatResponse{
		Reply:          reply,
		ConversationID: req.ConversationID,
	})
}
