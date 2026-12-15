package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
)

// NewHealthTool checks whether the data source is reachable.
func NewHealthTool(src datasource.Source) Tool {
	return newTool(
		"check_data_source_health",
		"Checks whether the business's database is reachable and healthy.",
		`{"type": "object", "properties": {}, "additionalProperties": false}`,
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			if err := src.Health(ctx); err != nil {
				return map[string]string{"status": "unavailable", "source": src.Kind()}, err
			}
			return map[string]string{"status": "healthy", "source": src.Kind()}, nil
		},
	)
}
