package datasource

import (
	"fmt"
	"sort"
	"time"
)

// GroupRow is one aggregated group, before sorting and limiting.
type GroupRow struct {
	// Key orders groups when sorting by "group" (labels joined in order).
	Key    string
	Labels map[string]any
	// Values holds "count" and each metric's Key().
	Values map[string]any
}

// SortGroups orders rows as q asks (by a metric, count or group label),
// applies q.Limit and returns them in result form:
// {"group": {...labels}, "count": n, "sum_x": ...}.
func SortGroups(rows []GroupRow, q AggQuery) []map[string]any {
	sortBy := q.SortBy
	if sortBy == "" {
		sortBy = "count"
		for _, m := range q.Metrics {
			if m.Op != "count" {
				sortBy = m.Key()
				break
			}
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		if sortBy == "group" {
			if q.Asc {
				return rows[i].Key < rows[j].Key
			}
			return rows[i].Key > rows[j].Key
		}
		vi, _ := ToFloat(rows[i].Values[sortBy])
		vj, _ := ToFloat(rows[j].Values[sortBy])
		if vi == vj {
			return rows[i].Key < rows[j].Key
		}
		if q.Asc {
			return vi < vj
		}
		return vi > vj
	})

	limit := q.Limit
	if limit <= 0 {
		limit = DefaultGroupLimit
	}
	limit = min(limit, MaxGroupLimit)

	out := make([]map[string]any, 0, min(limit, len(rows)))
	for i, r := range rows {
		if i >= limit {
			break
		}
		row := map[string]any{"group": r.Labels}
		for k, v := range r.Values {
			row[k] = v
		}
		out = append(out, row)
	}
	return out
}

// BucketLabel formats t for a date bucket: day 2026-11-02, week 2026-W45,
// month 2026-11, year 2026.
func BucketLabel(t time.Time, bucket string) string {
	switch bucket {
	case "day":
		return t.Format("2006-01-02")
	case "week":
		y, w := t.ISOWeek()
		return fmt.Sprintf("%d-W%02d", y, w)
	case "month":
		return t.Format("2006-01")
	case "year":
		return t.Format("2006")
	}
	return t.Format("2006-01-02")
}
