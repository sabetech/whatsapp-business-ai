package sqlsource

import (
	"context"
	"fmt"
	"math"
	"strings"

	"opk-whatsapp-ai/internal/datasource"
)

// maxGroups caps how many groups one aggregation reads back for sorting.
const maxGroups = 10000

var bucketFormats = map[string]string{
	"day":   "%Y-%m-%d",
	"week":  "%x-W%v", // ISO year and week, e.g. 2026-W45
	"month": "%Y-%m",
	"year":  "%Y",
}

// Aggregate computes totals and grouped metrics in the database.
func (s *Source) Aggregate(ctx context.Context, q datasource.AggQuery) (*datasource.AggResult, error) {
	if len(q.GroupBy) > datasource.MaxGroupBy {
		return nil, fmt.Errorf("group_by supports at most %d fields", datasource.MaxGroupBy)
	}
	if err := datasource.ValidateMetrics(q.Metrics); err != nil {
		return nil, err
	}

	b, err := s.newBuilder(ctx, q.Collection)
	if err != nil {
		return nil, err
	}

	metricExprs := []string{"COUNT(*)"}
	var metrics []datasource.Metric
	for _, m := range q.Metrics {
		if m.Op == "count" {
			continue
		}
		expr, _, err := b.column(m.Field)
		if err != nil {
			return nil, err
		}
		metricExprs = append(metricExprs, fmt.Sprintf("%s(%s)", strings.ToUpper(m.Op), expr))
		metrics = append(metrics, m)
	}

	groupExprs := make([]string, len(q.GroupBy))
	for i, p := range q.GroupBy {
		if err := datasource.ValidatePath(p, true); err != nil {
			return nil, err
		}
		base, bucket := datasource.SplitBucket(p)
		expr, _, err := b.column(base)
		if err != nil {
			return nil, err
		}
		if bucket != "" {
			expr = fmt.Sprintf("DATE_FORMAT(%s, '%s')", expr, bucketFormats[bucket])
		}
		groupExprs[i] = expr
	}

	where, err := b.where(q.Where)
	if err != nil {
		return nil, err
	}
	from := b.from()

	// Totals over every matching record.
	totalVals, err := s.scanMetricRow(ctx, "SELECT "+strings.Join(metricExprs, ", ")+from+where, b.args, len(metricExprs))
	if err != nil {
		return nil, err
	}
	count, _ := datasource.ToFloat(totalVals[0])
	result := &datasource.AggResult{
		RecordsScanned: int(count),
		Totals:         metricValues(totalVals, metrics),
	}
	if len(q.GroupBy) == 0 {
		return result, nil
	}

	query := "SELECT " + strings.Join(groupExprs, ", ") + ", " + strings.Join(metricExprs, ", ") +
		from + where + " GROUP BY " + strings.Join(groupExprs, ", ") + fmt.Sprintf(" LIMIT %d", maxGroups+1)

	rows, err := s.db.QueryContext(ctx, query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate %s: %w", q.Collection, err)
	}
	defer rows.Close()

	n := len(groupExprs) + len(metricExprs)
	var groups []datasource.GroupRow
	for rows.Next() {
		vals := make([]any, n)
		ptrs := make([]any, n)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}

		labels := make(map[string]any, len(q.GroupBy))
		parts := make([]string, len(q.GroupBy))
		for i, p := range q.GroupBy {
			parts[i] = label(convert(vals[i], ""))
			labels[p] = parts[i]
		}
		groups = append(groups, datasource.GroupRow{
			Key:    strings.Join(parts, "\x1f"),
			Labels: labels,
			Values: metricValues(vals[len(groupExprs):], metrics),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(groups) > maxGroups {
		groups = groups[:maxGroups]
		result.Truncated = true
	}
	result.TotalGroups = len(groups)
	result.Groups = datasource.SortGroups(groups, q)
	return result, nil
}

func (s *Source) scanMetricRow(ctx context.Context, query string, args []any, n int) ([]any, error) {
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(ptrs...); err != nil {
		return nil, fmt.Errorf("aggregate: %w", err)
	}
	return vals, nil
}

// metricValues maps COUNT(*) followed by each metric's value to result keys.
func metricValues(vals []any, metrics []datasource.Metric) map[string]any {
	count, _ := datasource.ToFloat(convert(vals[0], "decimal"))
	out := map[string]any{"count": int(count)}
	for i, m := range metrics {
		v, ok := datasource.ToFloat(convert(vals[i+1], "decimal"))
		if !ok {
			out[m.Key()] = nil
			continue
		}
		out[m.Key()] = math.Round(v*100) / 100
	}
	return out
}

func label(v any) string {
	switch t := v.(type) {
	case nil:
		return "(none)"
	case string:
		if t == "" {
			return "(none)"
		}
		return t
	default:
		return fmt.Sprint(t)
	}
}
