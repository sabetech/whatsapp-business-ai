package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/tools"
)

const maxToolRounds = 8
const maxToolCallsPerRound = 5

type Agent struct {
	llmClient    *llm.Client
	registry     *tools.Registry
	loc          *time.Location
	currency     string
	instructions string
	// core replaces the default core prompt when set.
	core string
}

// New creates an agent. instructions is the business-specific part of the
// system prompt: what the business does, its rules and its data
// conventions.
func New(llmClient *llm.Client, registry *tools.Registry, loc *time.Location, currency, instructions string) *Agent {
	if loc == nil {
		loc = time.UTC
	}
	return &Agent{
		llmClient:    llmClient,
		registry:     registry,
		loc:          loc,
		currency:     currency,
		instructions: instructions,
	}
}

// NewWithCore creates an agent whose core prompt (how to behave and use the
// tools) is core instead of the default one for business data tools, e.g.
// for a parent who only has a few purpose-built tools.
func NewWithCore(llmClient *llm.Client, registry *tools.Registry, loc *time.Location, currency, core, instructions string) *Agent {
	a := New(llmClient, registry, loc, currency, instructions)
	a.core = core
	return a
}

// Caller describes who is asking and through which channel.
type Caller struct {
	Name    string
	Role    string
	Channel string // e.g. "whatsapp"; empty for the HTTP API
	// History is the conversation so far, oldest first. Empty starts a
	// new conversation.
	History []Turn
}

// Turn is one earlier exchange: what the person asked and what the
// assistant answered. Only the text is kept, not the data tools returned.
type Turn struct {
	User      string
	Assistant string
}

// Run answers a message from the HTTP API.
func (a *Agent) Run(ctx context.Context, userMessage string) (string, error) {
	return a.RunForCaller(ctx, userMessage, Caller{})
}

// RunForCaller answers a message, tailoring the reply to the caller and channel.
func (a *Agent) RunForCaller(ctx context.Context, userMessage string, caller Caller) (string, error) {
	messages := []llm.Message{{
		Role:    "system",
		Content: buildSystemPrompt(a.core, time.Now().In(a.loc), a.currency, a.instructions) + callerPrompt(caller),
	}}
	for _, t := range caller.History {
		messages = append(messages,
			llm.Message{Role: "user", Content: t.User},
			llm.Message{Role: "assistant", Content: t.Assistant},
		)
	}
	messages = append(messages, llm.Message{Role: "user", Content: userMessage})

	definitions := a.registry.Definitions()

	for range maxToolRounds {
		response, err := a.llmClient.ChatWithTools(
			ctx,
			messages,
			definitions,
		)
		if err != nil {
			return "", fmt.Errorf("get LLM response: %w", err)
		}

		// The model has finished responding.
		if len(response.ToolCalls) == 0 {
			return response.Content, nil
		}

		// Preserve the assistant's tool-call message in the conversation.
		messages = append(messages, llm.Message{
			Role:      "assistant",
			Content:   response.Content,
			ToolCalls: response.ToolCalls,
		})

		if len(response.ToolCalls) > maxToolCallsPerRound {
			return "", fmt.Errorf("LLM requested too many tool calls in one round")
		}

		// Execute each requested tool.
		for _, call := range response.ToolCalls {
			result, err := a.registry.Execute(
				ctx,
				call.Function.Name,
				json.RawMessage(call.Function.Arguments),
			)

			var toolResult any

			if err != nil {
				toolResult = map[string]string{
					"error": err.Error(),
				}
			} else {
				toolResult = result
			}

			resultJSON, marshalErr := json.Marshal(toolResult)
			if marshalErr != nil {
				resultJSON = []byte(`{"error":"Unable to encode tool result"}`)
			}

			// Send the tool result back to the model.
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Content:    string(resultJSON),
			})
		}
	}

	return "", fmt.Errorf("agent exceeded maximum tool-calling rounds")
}

// ToolNames lists the tools the agent can call.
func (a *Agent) ToolNames() []string {
	defs := a.registry.Definitions()
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Function.Name
	}
	return names
}
