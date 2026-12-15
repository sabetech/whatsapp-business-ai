// Package pbsource adapts a PocketBase server to datasource.Source.
package pbsource

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/pocketbase"
)

const schemaTTL = 5 * time.Minute

// Source reads a PocketBase server.
type Source struct {
	pb     *pocketbase.Client
	access *datasource.Access
	loc    *time.Location

	mu       sync.Mutex
	cached   *schema
	cachedAt time.Time
}

var _ datasource.Source = (*Source)(nil)

// New returns a Source over an authenticated PocketBase client. loc is the
// business timezone used for date buckets.
func New(pb *pocketbase.Client, access *datasource.Access, loc *time.Location) *Source {
	if loc == nil {
		loc = time.UTC
	}
	return &Source{pb: pb, access: access, loc: loc}
}

// Client returns the underlying PocketBase client, for PocketBase-specific
// report tools.
func (s *Source) Client() *pocketbase.Client { return s.pb }

// Access returns the collection access policy.
func (s *Source) Access() *datasource.Access { return s.access }

func (s *Source) Kind() string { return "pocketbase" }

func (s *Source) Health(ctx context.Context) error { return s.pb.Health(ctx) }

func (s *Source) Notes() string {
	return `Data conventions (PocketBase):
- Datetimes are stored in UTC. Compare them with 'YYYY-MM-DD HH:MM:SS' values in UTC, e.g. {"field": "created", "op": ">=", "value": "2026-11-01 00:00:00"}.
- Record IDs are 15-character strings; relation fields hold the related record's ID.
- Empty text, date and relation fields are '' (use the empty / not_empty operators).`
}

// ---- Schema --------------------------------------------------------------

type collectionSchema struct {
	name   string
	fields map[string]pocketbase.CollectionField
	order  []string
}

type schema struct {
	byName map[string]*collectionSchema
	byID   map[string]string
}

func (s *Source) schema(ctx context.Context) (*schema, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cached != nil && time.Since(s.cachedAt) < schemaTTL {
		return s.cached, nil
	}

	cols, err := s.pb.ListCollections(ctx)
	if err != nil {
		if s.cached != nil {
			return s.cached, nil // serve stale schema rather than fail
		}
		return nil, err
	}

	sch := &schema{byName: map[string]*collectionSchema{}, byID: map[string]string{}}
	for _, c := range cols {
		cs := &collectionSchema{name: c.Name, fields: map[string]pocketbase.CollectionField{}}
		for _, f := range c.Fields {
			cs.fields[f.Name] = f
			cs.order = append(cs.order, f.Name)
		}
		sch.byName[c.Name] = cs
		sch.byID[c.ID] = c.Name
	}

	s.cached, s.cachedAt = sch, time.Now()
	return sch, nil
}

// resolve walks a dotted path from collection, checking that every
// collection it reaches is readable, and returns the final field's type.
func (sch *schema) resolve(access *datasource.Access, collection, path string) (fieldInfo, error) {
	if err := access.Check(collection); err != nil {
		return fieldInfo{}, err
	}

	segs := strings.Split(path, ".")
	cur := collection
	var info fieldInfo

	for i, seg := range segs {
		cs := sch.byName[cur]
		if cs == nil {
			return fieldInfo{}, fmt.Errorf("unknown collection %q", cur)
		}

		f, ok := cs.fields[seg]
		if !ok {
			// System fields exist even when an older schema omits them.
			if seg == "id" || seg == "created" || seg == "updated" {
				f = pocketbase.CollectionField{Name: seg, Type: "text"}
			} else {
				return fieldInfo{}, fmt.Errorf("unknown field %q on collection %q; call list_collections to see its fields", seg, cur)
			}
		}
		if f.Hidden || datasource.IsSensitiveField(seg) {
			return fieldInfo{}, fmt.Errorf("field %q cannot be used", path)
		}
		if f.MaxSelect > 1 {
			info.Multi = true
		}

		if i == len(segs)-1 {
			info.Type = f.Type
			return info, nil
		}

		if f.Type != "relation" {
			return fieldInfo{}, fmt.Errorf("%q in %q is not a relation field, so it cannot be followed with a dot", seg, path)
		}
		target := sch.byID[f.CollectionID]
		if err := access.Check(target); err != nil {
			return fieldInfo{}, fmt.Errorf("%q leads to a collection that is not permitted", path)
		}
		cur = target
	}
	return info, nil
}

func (s *Source) resolver(ctx context.Context) (resolver, error) {
	sch, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}
	return func(collection, path string) (fieldInfo, error) {
		return sch.resolve(s.access, collection, path)
	}, nil
}

// filter translates a structured filter for collection.
func (s *Source) filter(ctx context.Context, collection string, where datasource.Filter) (string, error) {
	if len(where) == 0 {
		return "", nil
	}
	resolve, err := s.resolver(ctx)
	if err != nil {
		return "", err
	}
	return translate(collection, where, resolve)
}

// checkPaths validates output and sort paths.
func (s *Source) checkPaths(ctx context.Context, collection string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	sch, err := s.schema(ctx)
	if err != nil {
		return err
	}
	for _, p := range paths {
		if err := datasource.ValidatePath(p, false); err != nil {
			return err
		}
		if _, err := sch.resolve(s.access, collection, p); err != nil {
			return err
		}
	}
	return nil
}

// ---- Source methods ------------------------------------------------------

func (s *Source) Collections(ctx context.Context) ([]datasource.Collection, error) {
	sch, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}

	var out []datasource.Collection
	for name, cs := range sch.byName {
		if !s.access.Allowed(name) {
			continue
		}
		col := datasource.Collection{Name: name}
		for _, fname := range cs.order {
			f := cs.fields[fname]
			if f.Hidden || datasource.IsSensitiveField(fname) {
				continue
			}
			field := datasource.Field{Name: fname, Type: f.Type}
			if f.Type == "relation" {
				field.Relation = sch.byID[f.CollectionID]
			}
			col.Fields = append(col.Fields, field)
		}
		out = append(out, col)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Source) Find(ctx context.Context, q datasource.Query) (*datasource.Page, error) {
	if err := s.access.Check(q.Collection); err != nil {
		return nil, err
	}

	sortPaths := make([]string, len(q.Sort))
	sortParts := make([]string, len(q.Sort))
	for i, srt := range q.Sort {
		sortPaths[i] = srt.Field
		sortParts[i] = srt.Field
		if srt.Desc {
			sortParts[i] = "-" + srt.Field
		}
	}
	if err := s.checkPaths(ctx, q.Collection, append(sortPaths, q.Fields...)); err != nil {
		return nil, err
	}

	filter, err := s.filter(ctx, q.Collection, q.Where)
	if err != nil {
		return nil, err
	}

	page, perPage := max(q.Page, 1), q.PerPage
	if perPage <= 0 {
		perPage = 20
	}
	perPage = min(perPage, datasource.MaxPerPage)

	opts := pocketbase.ListOptions{
		Filter:  filter,
		Sort:    strings.Join(sortParts, ","),
		Page:    page,
		PerPage: perPage,
	}
	if hasDotted(q.Fields) {
		opts.Expand = expandFor(q.Fields)
	} else if len(q.Fields) > 0 {
		opts.Fields = strings.Join(q.Fields, ",")
	}

	res, err := s.pb.ListRecords(ctx, q.Collection, opts)
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, len(res.Items))
	for i, rec := range res.Items {
		items[i] = project(rec, q.Fields)
	}
	datasource.Redact(items)

	return &datasource.Page{Page: res.Page, PerPage: perPage, Total: res.TotalItems, Items: items}, nil
}

func (s *Source) Count(ctx context.Context, collection string, where datasource.Filter) (int, error) {
	if err := s.access.Check(collection); err != nil {
		return 0, err
	}
	filter, err := s.filter(ctx, collection, where)
	if err != nil {
		return 0, err
	}
	return s.pb.CountRecords(ctx, collection, filter)
}

func (s *Source) Get(ctx context.Context, collection, id string, fields []string) (map[string]any, error) {
	if err := s.access.Check(collection); err != nil {
		return nil, err
	}
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	if err := s.checkPaths(ctx, collection, fields); err != nil {
		return nil, err
	}

	rec, err := s.pb.GetRecord(ctx, collection, id, expandFor(fields))
	if err != nil {
		if errors.Is(err, pocketbase.ErrNotFound) {
			return nil, datasource.ErrNotFound
		}
		return nil, err
	}

	out := project(rec, fields)
	datasource.Redact(out)
	return out, nil
}
