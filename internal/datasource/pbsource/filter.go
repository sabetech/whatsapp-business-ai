package pbsource

import (
	"fmt"
	"strconv"
	"strings"

	"opk-whatsapp-ai/internal/datasource"
)

// fieldInfo is what the translator needs to know about a resolved path.
type fieldInfo struct {
	Type string
	// Multi is true when any segment of the path is multi-valued, in which
	// case PocketBase's "any" operators (?=, ?~, ...) are used.
	Multi bool
}

// resolver looks up a field path on a collection, checking access to every
// collection the path traverses.
type resolver func(collection, path string) (fieldInfo, error)

// translate turns a structured filter into an escaped PocketBase filter.
func translate(collection string, where datasource.Filter, resolve resolver) (string, error) {
	if err := where.Validate(); err != nil {
		return "", err
	}

	clauses := make([]string, 0, len(where))
	for _, c := range where {
		if len(c.Any) > 0 {
			ors := make([]string, 0, len(c.Any))
			for _, sub := range c.Any {
				s, err := comparison(collection, sub, resolve)
				if err != nil {
					return "", err
				}
				ors = append(ors, "("+s+")")
			}
			clauses = append(clauses, strings.Join(ors, " || "))
			continue
		}

		s, err := comparison(collection, c, resolve)
		if err != nil {
			return "", err
		}
		clauses = append(clauses, s)
	}
	return And(clauses...), nil
}

func comparison(collection string, c datasource.Condition, resolve resolver) (string, error) {
	info, err := resolve(collection, c.Field)
	if err != nil {
		return "", err
	}

	op := func(o string) string {
		if info.Multi {
			return "?" + o
		}
		return o
	}

	switch c.Op {
	case datasource.OpEq, datasource.OpNeq, datasource.OpGt, datasource.OpGte, datasource.OpLt, datasource.OpLte:
		lit, err := literal(c.Field, c.Value, info.Type)
		if err != nil {
			return "", err
		}
		return c.Field + " " + op(c.Op) + " " + lit, nil

	case datasource.OpContains, datasource.OpNotContains:
		o := "~"
		if c.Op == datasource.OpNotContains {
			o = "!~"
		}
		return c.Field + " " + op(o) + " " + Quote(text(c.Value)), nil

	case datasource.OpIn, datasource.OpNotIn:
		cmp, join := "=", " || "
		if c.Op == datasource.OpNotIn {
			cmp, join = "!=", " && "
		}
		vals := c.InValues()
		parts := make([]string, 0, len(vals))
		for _, v := range vals {
			lit, err := literal(c.Field, v, info.Type)
			if err != nil {
				return "", err
			}
			parts = append(parts, c.Field+" "+op(cmp)+" "+lit)
		}
		return strings.Join(parts, join), nil

	case datasource.OpEmpty, datasource.OpNotEmpty:
		cmp := "="
		if c.Op == datasource.OpNotEmpty {
			cmp = "!="
		}
		zero := "''"
		switch info.Type {
		case "number":
			zero = "0"
		case "bool":
			zero = "false"
		}
		return c.Field + " " + op(cmp) + " " + zero, nil
	}

	return "", fmt.Errorf("unsupported operator %q", c.Op)
}

// literal renders v as a PocketBase literal suited to the field type.
func literal(field string, v any, fieldType string) (string, error) {
	switch fieldType {
	case "number":
		f, ok := datasource.ToFloat(v)
		if !ok {
			return "", fmt.Errorf("value for %q must be a number, got %v", field, v)
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case "bool":
		switch t := v.(type) {
		case bool:
			return strconv.FormatBool(t), nil
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(t)); err == nil {
				return strconv.FormatBool(b), nil
			}
		}
		return "", fmt.Errorf("value for %q must be true or false, got %v", field, v)
	}
	return Quote(text(v)), nil
}

// text formats a scalar value as text.
func text(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}
