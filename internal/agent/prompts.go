package agent

import (
	"fmt"
	"strings"
	"time"
)

// corePrompt is the business-independent part of the system prompt: how to
// use the generic data tools and how to behave.
const corePrompt = `You are an assistant that answers questions about a business's records
for the people who run it, using the data tools available to you.

Using the data tools:
- Prefer a purpose-built report tool when one fits the question; it already
  applies the business rules.
- Otherwise use list_collections to learn collection and field names (never
  guess them), then aggregate_records for totals, averages and breakdowns,
  and count_records, search_records and get_record for lookups.
- Conditions ("where") are a list of {"field", "op", "value"} items that
  must all match; wrap alternatives in {"any": [...]}. Operators: =, !=, >,
  >=, <, <=, contains, not_contains, in / not_in (with "values"), empty,
  not_empty. Follow relations with dots, e.g. customer_id.name.

If a name matches several records, ask the user which one they mean. Never
invent data: only report what the tools return. If a tool returns an error,
try to correct your query; if you still cannot answer, explain the
limitation. Mention the date range you used when reporting figures. Be
professional, clear and concise.`

// whatsAppFormatting tells the model how to format replies for WhatsApp,
// which does not render Markdown tables or headings.
const whatsAppFormatting = `Format replies for WhatsApp:
- Never use Markdown tables, headings (#) or links in [text](url) form.
- Use *single asterisks* for bold, _underscores_ for italics and "- " for bullets.
- Keep replies short and scannable on a phone; lead with the answer.
- For lists of items, use one line per item, e.g. "- ABC MINI 330: 22 units (2,992)".`

// continuingConversation explains the earlier messages sent with a
// follow-up question.
const continuingConversation = `This conversation is continuing: the earlier questions and your answers
come before the latest message. Use them to understand follow-ups such as
"what about her attendance?", "and that class?" or "last week instead".
Earlier answers do not keep the records you looked up, so call the tools
again for any figures you need; never repeat or recalculate numbers from
memory. If the latest message starts a new topic, just answer it.`

// callerPrompt describes the caller and channel, if known.
func callerPrompt(c Caller) string {
	var b strings.Builder
	if c.Name != "" || c.Role != "" {
		fmt.Fprintf(&b, "\n\nYou are talking to %s (role: %s).", orUnknown(c.Name), orUnknown(c.Role))
	}
	if c.Channel == "whatsapp" {
		b.WriteString("\n\n" + whatsAppFormatting)
	}
	if len(c.History) > 0 {
		b.WriteString("\n\n" + continuingConversation)
	}
	return b.String()
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// buildSystemPrompt assembles the system prompt: the core rules, the
// business's own instructions, the currency rule and the current date, so
// amounts are labelled correctly and relative dates ("today") resolve.
func buildSystemPrompt(core string, now time.Time, currency, instructions string) string {
	if strings.TrimSpace(core) == "" {
		core = corePrompt
	}
	currencyRule := "Monetary amounts have no configured currency: report them as plain numbers and do not name or assume a currency."
	if currency != "" {
		currencyRule = fmt.Sprintf("All monetary amounts are in %s; label amounts with %s.", currency, currency)
	}

	parts := []string{core}
	if instructions = strings.TrimSpace(instructions); instructions != "" {
		parts = append(parts, instructions)
	}
	parts = append(parts,
		currencyRule,
		fmt.Sprintf("Current date and time: %s (timezone %s).", now.Format("Monday, 2 January 2006 15:04"), now.Location().String()),
	)
	return strings.Join(parts, "\n\n")
}
