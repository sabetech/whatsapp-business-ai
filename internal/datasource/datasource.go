// Package datasource defines the storage-independent interface the agent's
// data tools use, so the same tools can read PocketBase, MySQL or any other
// backend through an adapter.
//
// The model never writes a query language. It sends structured filters
// (Filter) that each adapter translates into its own safe form: an escaped
// PocketBase filter, or parameterized SQL.
package datasource

import (
	"context"
	"errors"
)

// Source is a read-only view of a business's data.
type Source interface {
	// Kind names the backend, e.g. "pocketbase" or "mysql".
	Kind() string

	// Health reports whether the backend is reachable.
	Health(ctx context.Context) error

	// Collections lists the collections (tables) the agent may read, with
	// their readable fields.
	Collections(ctx context.Context) ([]Collection, error)

	// Find returns records matching q.
	Find(ctx context.Context, q Query) (*Page, error)

	// Count returns the number of records in collection matching where.
	Count(ctx context.Context, collection string, where Filter) (int, error)

	// Get returns one record by primary key. fields works as in Query.
	Get(ctx context.Context, collection, id string, fields []string) (map[string]any, error)

	// Aggregate computes grouped metrics.
	Aggregate(ctx context.Context, q AggQuery) (*AggResult, error)

	// Notes describes the backend's data conventions (how dates are stored,
	// what IDs look like) for the model.
	Notes() string
}

// ErrNotFound is returned by Get when no record has the given ID.
var ErrNotFound = errors.New("record not found")

// ErrUnavailable means an organization's data source cannot be reached
// right now. It affects that organization only.
var ErrUnavailable = errors.New("data source unavailable")

// Field describes a readable field.
type Field struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Relation is the collection this field points to, if it is a relation
	// (PocketBase relation field or SQL foreign key).
	Relation string `json:"relation,omitempty"`
}

// Collection describes a readable collection (table).
type Collection struct {
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

// Sort orders results by a field.
type Sort struct {
	Field string `json:"field"`
	Desc  bool   `json:"desc,omitempty"`
}

// Query selects records from one collection.
type Query struct {
	Collection string
	Where      Filter
	Sort       []Sort
	// Fields lists the fields to return; dotted paths read through
	// relations (customer_id.name) and are returned under that same key.
	// Empty returns the record's own fields.
	Fields []string
	// Page is 1-based; PerPage is the page size.
	Page    int
	PerPage int
}

// Page is one page of results.
type Page struct {
	Page    int              `json:"page"`
	PerPage int              `json:"per_page"`
	Total   int              `json:"total_items"`
	Items   []map[string]any `json:"items"`
}

// Metric is one aggregate to compute. Op is count, sum, avg, min or max.
type Metric struct {
	Op    string `json:"op"`
	Field string `json:"field,omitempty"`
}

// AggQuery computes metrics over a collection, optionally grouped.
type AggQuery struct {
	Collection string
	Where      Filter
	// GroupBy lists fields to group by; a date field may carry a bucket
	// suffix: field:day, :week, :month or :year.
	GroupBy []string
	Metrics []Metric
	// SortBy is a metric key (e.g. sum_amount), "count" or "group". Empty
	// sorts by the first non-count metric, else count.
	SortBy string
	Asc    bool
	Limit  int
}

// AggResult is the result of an aggregation. Metric values are keyed by
// Metric.Key(); "count" is always present.
type AggResult struct {
	RecordsScanned int              `json:"records_scanned"`
	Truncated      bool             `json:"truncated,omitempty"`
	Totals         map[string]any   `json:"totals"`
	TotalGroups    int              `json:"total_groups,omitempty"`
	Groups         []map[string]any `json:"groups,omitempty"`
}

// Limits shared by all adapters.
const (
	DefaultGroupLimit = 50
	MaxGroupLimit     = 200
	MaxGroupBy        = 3
	MaxMetrics        = 6
	MaxPerPage        = 50
)
