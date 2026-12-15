package datasource

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Filter is a list of conditions that must all match (AND).
type Filter []Condition

// Condition is either a comparison (Field, Op, Value/Values) or an OR group
// (Any), never both. OR groups contain comparisons only.
type Condition struct {
	Field  string      `json:"field,omitempty"`
	Op     string      `json:"op,omitempty"`
	Value  any         `json:"value,omitempty"`
	Values []any       `json:"values,omitempty"`
	Any    []Condition `json:"any,omitempty"`
}

// Comparison operators.
const (
	OpEq          = "="
	OpNeq         = "!="
	OpGt          = ">"
	OpGte         = ">="
	OpLt          = "<"
	OpLte         = "<="
	OpContains    = "contains"
	OpNotContains = "not_contains"
	OpIn          = "in"
	OpNotIn       = "not_in"
	OpEmpty       = "empty"
	OpNotEmpty    = "not_empty"
)

// Ops lists every supported operator, in the order shown to the model.
var Ops = []string{OpEq, OpNeq, OpGt, OpGte, OpLt, OpLte, OpContains, OpNotContains, OpIn, OpNotIn, OpEmpty, OpNotEmpty}

var validOps = func() map[string]bool {
	m := make(map[string]bool, len(Ops))
	for _, op := range Ops {
		m[op] = true
	}
	return m
}()

const (
	maxConditions = 25
	maxInValues   = 100
)

// Eq, And and friends build filters in Go code (report tools).
func Eq(field string, value any) Condition { return Condition{Field: field, Op: OpEq, Value: value} }
func Cmp(field, op string, value any) Condition {
	return Condition{Field: field, Op: op, Value: value}
}
func In(field string, values ...any) Condition {
	return Condition{Field: field, Op: OpIn, Values: values}
}
func IsEmpty(field string) Condition     { return Condition{Field: field, Op: OpEmpty} }
func AnyOf(conds ...Condition) Condition { return Condition{Any: conds} }

// Validate checks the filter's shape: known operators, valid field paths,
// values present where needed, and size limits.
func (f Filter) Validate() error {
	n := 0
	for _, c := range f {
		if len(c.Any) > 0 {
			if c.Field != "" || c.Op != "" {
				return fmt.Errorf("a condition cannot have both 'any' and 'field'")
			}
			for _, sub := range c.Any {
				if len(sub.Any) > 0 {
					return fmt.Errorf("'any' groups cannot be nested")
				}
				if err := sub.validate(); err != nil {
					return err
				}
				n++
			}
			continue
		}
		if err := c.validate(); err != nil {
			return err
		}
		n++
	}
	if n > maxConditions {
		return fmt.Errorf("too many conditions (%d); at most %d are allowed", n, maxConditions)
	}
	return nil
}

func (c Condition) validate() error {
	if err := ValidatePath(c.Field, false); err != nil {
		return err
	}
	if !validOps[c.Op] {
		return fmt.Errorf("unsupported operator %q; use one of %s", c.Op, strings.Join(Ops, ", "))
	}
	switch c.Op {
	case OpEmpty, OpNotEmpty:
		return nil
	case OpIn, OpNotIn:
		vals := c.InValues()
		if len(vals) == 0 {
			return fmt.Errorf("operator %q on %q needs 'values'", c.Op, c.Field)
		}
		if len(vals) > maxInValues {
			return fmt.Errorf("operator %q accepts at most %d values", c.Op, maxInValues)
		}
		for _, v := range vals {
			if !isScalar(v) {
				return fmt.Errorf("invalid value in %q list for %q", c.Op, c.Field)
			}
		}
		return nil
	}
	if c.Value == nil {
		return fmt.Errorf("operator %q on %q needs a 'value'", c.Op, c.Field)
	}
	if !isScalar(c.Value) {
		return fmt.Errorf("value for %q must be a string, number or boolean", c.Field)
	}
	return nil
}

// InValues returns the values of an in/not_in condition, accepting a list
// given either as Values or as Value.
func (c Condition) InValues() []any {
	if len(c.Values) > 0 {
		return c.Values
	}
	if list, ok := c.Value.([]any); ok {
		return list
	}
	if c.Value != nil {
		return []any{c.Value}
	}
	return nil
}

func isScalar(v any) bool {
	switch v.(type) {
	case string, float64, int, int64, bool, json.Number:
		return true
	}
	return false
}

// Paths returns every field path the filter references.
func (f Filter) Paths() []string {
	var paths []string
	for _, c := range f {
		if len(c.Any) > 0 {
			for _, sub := range c.Any {
				paths = append(paths, sub.Field)
			}
			continue
		}
		paths = append(paths, c.Field)
	}
	return paths
}

// And returns a new filter with extra conditions appended.
func (f Filter) And(conds ...Condition) Filter {
	out := make(Filter, 0, len(f)+len(conds))
	out = append(out, f...)
	return append(out, conds...)
}

var (
	pathPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*){0,4}$`)
	bucketNames = map[string]bool{"day": true, "week": true, "month": true, "year": true}
)

// ValidatePath checks a field path: up to five identifiers joined by dots,
// optionally (when allowBucket) followed by :day, :week, :month or :year.
// Sensitive fields are rejected.
func ValidatePath(path string, allowBucket bool) error {
	base, bucket, hasBucket := strings.Cut(path, ":")
	if hasBucket && (!allowBucket || !bucketNames[bucket]) {
		return fmt.Errorf("invalid field path %q", path)
	}
	if !pathPattern.MatchString(base) {
		return fmt.Errorf("invalid field path %q", path)
	}
	for _, seg := range strings.Split(base, ".") {
		if IsSensitiveField(seg) {
			return fmt.Errorf("field %q cannot be used", path)
		}
	}
	return nil
}

// SplitBucket separates "field:month" into ("field", "month").
func SplitBucket(path string) (string, string) {
	base, bucket, _ := strings.Cut(path, ":")
	return base, bucket
}

// ValidateMetrics checks metric ops and fields.
func ValidateMetrics(metrics []Metric) error {
	if len(metrics) > MaxMetrics {
		return fmt.Errorf("at most %d metrics are supported", MaxMetrics)
	}
	for _, m := range metrics {
		switch m.Op {
		case "count":
			continue
		case "sum", "avg", "min", "max":
		default:
			return fmt.Errorf("unsupported metric op %q", m.Op)
		}
		if m.Field == "" {
			return fmt.Errorf("metric %q requires a field", m.Op)
		}
		if err := ValidatePath(m.Field, false); err != nil {
			return err
		}
	}
	return nil
}

// Key is the result key for a metric, e.g. "sum_amount" or "count".
func (m Metric) Key() string {
	if m.Op == "count" {
		return "count"
	}
	return m.Op + "_" + strings.ReplaceAll(m.Field, ".", "_")
}

// ToFloat converts a numeric value (or numeric string) to float64.
func ToFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case uint64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case []byte:
		f, err := strconv.ParseFloat(string(t), 64)
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}
