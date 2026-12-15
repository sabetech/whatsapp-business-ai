package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
)

// NewRetrieveTool fetches a single record by ID.
func NewRetrieveTool(src datasource.Source) Tool {
	return newTool(
		"get_record",
		"Retrieves a single record by its ID from a collection.",
		`{
			"type": "object",
			"properties": {
				"collection": {"type": "string", "description": "Collection name, as returned by list_collections."},
				"id": {"type": "string", "description": "The record ID."},
				"fields": {
					"type": "array",
					"items": {"type": "string"},
					"description": "Optional fields to return. Related fields can be read with dots, e.g. customer_id.name."
				}
			},
			"required": ["collection", "id"],
			"additionalProperties": false
		}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Collection string   `json:"collection"`
				ID         string   `json:"id"`
				Fields     []string `json:"fields"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return nil, err
			}
			return src.Get(ctx, args.Collection, args.ID, args.Fields)
		},
	)
}
