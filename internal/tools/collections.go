package tools

import (
	"context"
	"encoding/json"

	"opk-whatsapp-ai/internal/datasource"
)

// NewListCollectionsTool lets the model discover which collections exist and
// what fields they have, so it can build valid queries.
func NewListCollectionsTool(src datasource.Source) Tool {
	return newTool(
		"list_collections",
		"Lists the data collections (tables) available, with each collection's field names and types. "+
			"Relation fields name the collection they point to. Call this first when unsure which collection or field holds the information you need.",
		`{"type": "object", "properties": {}, "additionalProperties": false}`,
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			collections, err := src.Collections(ctx)
			if err != nil {
				return nil, err
			}

			type collectionInfo struct {
				Name   string            `json:"name"`
				Fields map[string]string `json:"fields"`
			}

			result := make([]collectionInfo, 0, len(collections))
			for _, col := range collections {
				fields := make(map[string]string, len(col.Fields))
				for _, f := range col.Fields {
					if f.Relation != "" {
						fields[f.Name] = "relation to " + f.Relation
					} else {
						fields[f.Name] = f.Type
					}
				}
				result = append(result, collectionInfo{Name: col.Name, Fields: fields})
			}
			return result, nil
		},
	)
}
