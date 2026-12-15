package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/datasource/pbsource"
)

const maxScanRecords = pbsource.MaxScanRecords

type (
	metricSpec = datasource.Metric
	aggResult  = datasource.AggResult
)

// aggQuery is an aggregation with a raw PocketBase filter, used by the OPK
// report tools.
type aggQuery struct {
	Collection string
	Filter     string
	GroupBy    []string
	Metrics    []metricSpec
	// SortBy is a metric key, "count", or "group". Empty sorts by the first
	// metric (or count).
	SortBy string
	Asc    bool
	Limit  int
}

// aggregate runs a PocketBase aggregation with a raw filter (OPK reports).
func (e *Env) aggregate(ctx context.Context, q aggQuery) (*aggResult, error) {
	return e.pbs.AggregateRaw(ctx, datasource.AggQuery{
		Collection: q.Collection,
		GroupBy:    q.GroupBy,
		Metrics:    q.Metrics,
		SortBy:     q.SortBy,
		Asc:        q.Asc,
		Limit:      q.Limit,
	}, q.Filter)
}

// NewAggregateTool exposes aggregation to the model.
func NewAggregateTool(src datasource.Source) Tool {
	return newTool(
		"aggregate_records",
		"Computes count/sum/avg/min/max over records in a collection, optionally grouped by up to 3 fields. "+
			"Fields may follow relations with dots (e.g. customer_id.name). "+
			"Date fields can be bucketed with a suffix: date:day, :week, :month or :year. "+
			"Prefer a purpose-built report tool when one fits; use this for anything else.",
		`{
			"type": "object",
			"properties": {
				"collection": {"type": "string", "description": "Collection name, as returned by list_collections."},
				"where": `+whereSchema+`,
				"group_by": {
					"type": "array",
					"items": {"type": "string"},
					"maxItems": 3,
					"description": "Fields to group by, e.g. [\"product_id.name\"] or [\"date:month\", \"type\"]."
				},
				"metrics": {
					"type": "array",
					"maxItems": 6,
					"items": {
						"type": "object",
						"properties": {
							"op": {"type": "string", "enum": ["count", "sum", "avg", "min", "max"]},
							"field": {"type": "string", "description": "Numeric field (not needed for count)."}
						},
						"required": ["op"],
						"additionalProperties": false
					},
					"description": "Metrics to compute. The record count is always included."
				},
				"sort_by": {"type": "string", "description": "Metric key to sort groups by (e.g. sum_amount, count) or 'group'. Defaults to the first metric."},
				"ascending": {"type": "boolean", "description": "Sort ascending instead of descending."},
				"limit": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum groups to return (default 50)."}
			},
			"required": ["collection"],
			"additionalProperties": false
		}`,
		func(ctx context.Context, raw json.RawMessage) (any, error) {
			var args struct {
				Collection string            `json:"collection"`
				Where      datasource.Filter `json:"where"`
				GroupBy    []string          `json:"group_by"`
				Metrics    []metricSpec      `json:"metrics"`
				SortBy     string            `json:"sort_by"`
				Ascending  bool              `json:"ascending"`
				Limit      int               `json:"limit"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return nil, err
			}

			result, err := src.Aggregate(ctx, datasource.AggQuery{
				Collection: args.Collection,
				Where:      args.Where,
				GroupBy:    args.GroupBy,
				Metrics:    args.Metrics,
				SortBy:     args.SortBy,
				Asc:        args.Ascending,
				Limit:      args.Limit,
			})
			if err != nil {
				return nil, err
			}

			return map[string]any{
				"collection": args.Collection,
				"where":      args.Where,
				"result":     result,
			}, nil
		},
	)
}
