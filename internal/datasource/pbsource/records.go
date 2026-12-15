package pbsource

import (
	"strings"
	"time"
)

// GetPath reads a (possibly relation-traversing) dotted path from a record
// fetched with the matching expand, e.g. "order_id.customer_id.name".
func GetPath(rec map[string]any, path string) any {
	segs := strings.Split(path, ".")
	cur := rec

	for i, seg := range segs {
		if i == len(segs)-1 {
			return cur[seg]
		}

		expand, _ := cur["expand"].(map[string]any)
		if expand == nil {
			return nil
		}

		switch v := expand[seg].(type) {
		case map[string]any:
			cur = v
		case []any:
			if len(v) == 0 {
				return nil
			}
			m, ok := v[0].(map[string]any)
			if !ok {
				return nil
			}
			cur = m
		default:
			return nil
		}
	}
	return nil
}

// ParseTime parses a PocketBase datetime string (stored in UTC).
func ParseTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05.000Z", "2006-01-02 15:04:05Z", time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// FormatTime formats t as a PocketBase filter datetime (UTC).
func FormatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

// expandFor returns the PocketBase expand needed to resolve the given paths.
func expandFor(paths []string) string {
	seen := map[string]bool{}
	var expands []string
	for _, p := range paths {
		base, _, _ := strings.Cut(p, ":")
		segs := strings.Split(base, ".")
		if len(segs) < 2 {
			continue
		}
		e := strings.Join(segs[:len(segs)-1], ".")
		if !seen[e] {
			seen[e] = true
			expands = append(expands, e)
		}
	}
	return strings.Join(expands, ",")
}

// metaKeys are PocketBase response keys that are not record data.
var metaKeys = map[string]bool{"expand": true, "collectionId": true, "collectionName": true}

// project shapes a record for the model: the requested fields (dotted paths
// flattened under their path), or the record's own fields.
func project(rec map[string]any, fields []string) map[string]any {
	if len(fields) == 0 {
		out := make(map[string]any, len(rec))
		for k, v := range rec {
			if !metaKeys[k] {
				out[k] = v
			}
		}
		return out
	}

	out := make(map[string]any, len(fields))
	for _, f := range fields {
		out[f] = GetPath(rec, f)
	}
	return out
}

func hasDotted(paths []string) bool {
	for _, p := range paths {
		if strings.Contains(p, ".") {
			return true
		}
	}
	return false
}

// Quote returns s as a safely escaped PocketBase filter string literal.
func Quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return "'" + s + "'"
}

// And joins non-empty filter clauses with &&.
func And(clauses ...string) string {
	var parts []string
	for _, c := range clauses {
		if c = strings.TrimSpace(c); c != "" {
			parts = append(parts, "("+c+")")
		}
	}
	return strings.Join(parts, " && ")
}
