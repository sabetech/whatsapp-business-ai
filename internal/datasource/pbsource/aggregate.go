package pbsource

import (
	"context"
	"fmt"
	"math"
	"strings"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/pocketbase"
)

// MaxScanRecords caps how many records one aggregation reads. PocketBase
// has no GROUP BY API, so aggregation runs in memory over the matches.
const MaxScanRecords = 20000

// Aggregate translates q.Where and aggregates the matching records.
func (s *Source) Aggregate(ctx context.Context, q datasource.AggQuery) (*datasource.AggResult, error) {
	if err := s.checkAgg(ctx, q); err != nil {
		return nil, err
	}
	filter, err := s.filter(ctx, q.Collection, q.Where)
	if err != nil {
		return nil, err
	}
	return s.AggregateRaw(ctx, q, filter)
}

func (s *Source) checkAgg(ctx context.Context, q datasource.AggQuery) error {
	if err := s.access.Check(q.Collection); err != nil {
		return err
	}
	if len(q.GroupBy) > datasource.MaxGroupBy {
		return fmt.Errorf("group_by supports at most %d fields", datasource.MaxGroupBy)
	}
	if err := datasource.ValidateMetrics(q.Metrics); err != nil {
		return err
	}

	sch, err := s.schema(ctx)
	if err != nil {
		return err
	}
	for _, p := range q.GroupBy {
		if err := datasource.ValidatePath(p, true); err != nil {
			return err
		}
		base, _ := datasource.SplitBucket(p)
		if _, err := sch.resolve(s.access, q.Collection, base); err != nil {
			return err
		}
	}
	for _, m := range q.Metrics {
		if m.Op == "count" {
			continue
		}
		if _, err := sch.resolve(s.access, q.Collection, m.Field); err != nil {
			return err
		}
	}
	return nil
}

// AggregateRaw aggregates records matching a raw PocketBase filter. It is
// for trusted Go callers (report tools) that build their own filters; q.Where
// is ignored.
func (s *Source) AggregateRaw(ctx context.Context, q datasource.AggQuery, filter string) (*datasource.AggResult, error) {
	paths := append([]string{}, q.GroupBy...)
	for _, m := range q.Metrics {
		if m.Op != "count" {
			paths = append(paths, m.Field)
		}
	}

	records, truncated, err := s.pb.ListAll(ctx, q.Collection, pocketbase.ListOptions{
		Filter: filter,
		Expand: expandFor(paths),
	}, MaxScanRecords)
	if err != nil {
		return nil, err
	}

	return s.aggregateRecords(records, truncated, q), nil
}

func (s *Source) aggregateRecords(records []map[string]any, truncated bool, q datasource.AggQuery) *datasource.AggResult {
	total := newAccum(nil, "")
	groups := map[string]*accum{}

	for _, rec := range records {
		total.add(rec, q.Metrics)

		if len(q.GroupBy) == 0 {
			continue
		}

		labels := make(map[string]any, len(q.GroupBy))
		parts := make([]string, len(q.GroupBy))
		for i, p := range q.GroupBy {
			parts[i] = s.groupValue(rec, p)
			labels[p] = parts[i]
		}

		key := strings.Join(parts, "\x1f")
		a := groups[key]
		if a == nil {
			a = newAccum(labels, key)
			groups[key] = a
		}
		a.add(rec, q.Metrics)
	}

	result := &datasource.AggResult{
		RecordsScanned: len(records),
		Truncated:      truncated,
		Totals:         total.values(q.Metrics),
	}
	if len(q.GroupBy) == 0 {
		return result
	}

	rows := make([]datasource.GroupRow, 0, len(groups))
	for _, a := range groups {
		rows = append(rows, datasource.GroupRow{Key: a.key, Labels: a.group, Values: a.values(q.Metrics)})
	}
	result.TotalGroups = len(rows)
	result.Groups = datasource.SortGroups(rows, q)
	return result
}

// groupValue returns the grouping label for path, applying an optional
// date bucket suffix (:day, :week, :month, :year) in the business timezone.
func (s *Source) groupValue(rec map[string]any, path string) string {
	base, bucket := datasource.SplitBucket(path)
	v := GetPath(rec, base)

	if bucket != "" {
		str, _ := v.(string)
		t, ok := ParseTime(str)
		if !ok {
			return "(none)"
		}
		return datasource.BucketLabel(t.In(s.loc), bucket)
	}

	switch t := v.(type) {
	case nil:
		return "(none)"
	case string:
		if t == "" {
			return "(none)"
		}
		return t
	case []any:
		if len(t) == 0 {
			return "(none)"
		}
		return fmt.Sprint(t...)
	default:
		return fmt.Sprint(t)
	}
}

type accum struct {
	group map[string]any
	key   string
	count int
	sum   map[string]float64
	min   map[string]float64
	max   map[string]float64
	n     map[string]int
}

func newAccum(group map[string]any, key string) *accum {
	return &accum{
		group: group,
		key:   key,
		sum:   map[string]float64{},
		min:   map[string]float64{},
		max:   map[string]float64{},
		n:     map[string]int{},
	}
}

func (a *accum) add(rec map[string]any, metrics []datasource.Metric) {
	a.count++
	for _, m := range metrics {
		if m.Op == "count" {
			continue
		}
		v, ok := datasource.ToFloat(GetPath(rec, m.Field))
		if !ok {
			continue
		}
		f := m.Field
		if a.n[f] == 0 || v < a.min[f] {
			a.min[f] = v
		}
		if a.n[f] == 0 || v > a.max[f] {
			a.max[f] = v
		}
		a.sum[f] += v
		a.n[f]++
	}
}

func (a *accum) values(metrics []datasource.Metric) map[string]any {
	out := map[string]any{"count": a.count}
	for _, m := range metrics {
		f := m.Field
		switch m.Op {
		case "sum":
			out[m.Key()] = round2(a.sum[f])
		case "avg":
			if a.n[f] > 0 {
				out[m.Key()] = round2(a.sum[f] / float64(a.n[f]))
			} else {
				out[m.Key()] = nil
			}
		case "min":
			if a.n[f] > 0 {
				out[m.Key()] = round2(a.min[f])
			} else {
				out[m.Key()] = nil
			}
		case "max":
			if a.n[f] > 0 {
				out[m.Key()] = round2(a.max[f])
			} else {
				out[m.Key()] = nil
			}
		}
	}
	return out
}

func round2(f float64) float64 {
	return math.Round(f*100) / 100
}
