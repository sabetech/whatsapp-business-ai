package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
)

// NewCountTool counts records in a collection, optionally filtered.
func NewCountTool(src datasource.Source) Tool {
	return newTool(
		"count_records",
		"Counts records in a collection, optionally matching conditions.",
		`{
			"type": "object",
			"properties": {
				"collection": {"type": "string", "description": "Collection name, as returned by list_collections."},
				"where": `+whereSchema+`
			},
			"required": ["collection"],
			"additionalProperties": false
		}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Collection string            `json:"collection"`
				Where      datasource.Filter `json:"where"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return nil, err
			}

			count, err := src.Count(ctx, args.Collection, args.Where)
			if err != nil {
				return nil, err
			}

			return map[string]any{
				"collection": args.Collection,
				"where":      args.Where,
				"count":      count,
			}, nil
		},
	)
}
