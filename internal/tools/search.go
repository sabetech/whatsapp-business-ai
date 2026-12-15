package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
)

// NewSearchTool lists records in a collection matching conditions.
func NewSearchTool(src datasource.Source) Tool {
	return newTool(
		"search_records",
		"Searches records in a collection, with optional conditions, sort order and fields. "+
			"Returns at most 50 records per call; use page to see more.",
		`{
			"type": "object",
			"properties": {
				"collection": {"type": "string", "description": "Collection name, as returned by list_collections."},
				"where": `+whereSchema+`,
				"sort": {
					"type": "array",
					"description": "Optional sort order, e.g. [{\"field\": \"created\", \"desc\": true}].",
					"items": {
						"type": "object",
						"properties": {
							"field": {"type": "string"},
							"desc": {"type": "boolean", "description": "Sort descending (newest or largest first)."}
						},
						"required": ["field"],
						"additionalProperties": false
					}
				},
				"fields": {
					"type": "array",
					"items": {"type": "string"},
					"description": "Optional fields to return, to keep results small. Related fields can be read with dots, e.g. customer_id.name."
				},
				"limit": {"type": "integer", "minimum": 1, "maximum": 50, "description": "Records per page (default 20)."},
				"page": {"type": "integer", "minimum": 1, "description": "Page number (default 1)."}
			},
			"required": ["collection"],
			"additionalProperties": false
		}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Collection string            `json:"collection"`
				Where      datasource.Filter `json:"where"`
				Sort       []datasource.Sort `json:"sort"`
				Fields     []string          `json:"fields"`
				Limit      int               `json:"limit"`
				Page       int               `json:"page"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return nil, err
			}

			res, err := src.Find(ctx, datasource.Query{
				Collection: args.Collection,
				Where:      args.Where,
				Sort:       args.Sort,
				Fields:     args.Fields,
				Page:       args.Page,
				PerPage:    args.Limit,
			})
			if err != nil {
				return nil, err
			}

			totalPages := 0
			if res.PerPage > 0 {
				totalPages = (res.Total + res.PerPage - 1) / res.PerPage
			}
			return map[string]any{
				"collection":  args.Collection,
				"page":        res.Page,
				"total_items": res.Total,
				"total_pages": totalPages,
				"items":       res.Items,
			}, nil
		},
	)
}
