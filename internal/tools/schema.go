package tools

import (
	"encoding/json"
	"fmt"
)

// conditionProps are the JSON-schema properties of one filter condition.
const conditionProps = `
	"field": {"type": "string", "description": "Field name, as listed by list_collections. Follow relations with dots, e.g. customer_id.name."},
	"op": {"type": "string", "enum": ["=", "!=", ">", ">=", "<", "<=", "contains", "not_contains", "in", "not_in", "empty", "not_empty"]},
	"value": {"type": "string", "description": "Value to compare with, written as text: 'approved', '10', 'true', '2026-11-01 00:00:00'. Not used by empty / not_empty."},
	"values": {"type": "array", "items": {"type": "string"}, "description": "Values for in / not_in."}`

// whereSchema is the JSON schema of a structured filter: a list of
// conditions that must all match, where an item may instead be an "any"
// group of conditions of which at least one must match.
const whereSchema = `{
	"type": "array",
	"description": "Optional conditions that must ALL match. An item may instead be {\"any\": [conditions]} where at least one must match. Example: [{\"field\": \"status\", \"op\": \"=\", \"value\": \"approved\"}, {\"any\": [{\"field\": \"name\", \"op\": \"contains\", \"value\": \"Kofi\"}, {\"field\": \"phone\", \"op\": \"contains\", \"value\": \"024\"}]}]",
	"items": {
		"type": "object",
		"properties": {` + conditionProps + `,
			"any": {
				"type": "array",
				"description": "Conditions of which at least one must match.",
				"items": {
					"type": "object",
					"properties": {` + conditionProps + `},
					"required": ["field", "op"],
					"additionalProperties": false
				}
			}
		},
		"additionalProperties": false
	}
}`

func decodeArgs(raw json.RawMessage, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
