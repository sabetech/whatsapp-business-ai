package pbsource

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/pocketbase"
)

var testCollections = []map[string]any{
	{"id": "c_orders", "name": "orders", "fields": []map[string]any{
		{"name": "id", "type": "text"},
		{"name": "status", "type": "select"},
		{"name": "total", "type": "number"},
		{"name": "paid", "type": "bool"},
		{"name": "date_time", "type": "date"},
		{"name": "customer_id", "type": "relation", "collectionId": "c_customers", "maxSelect": 1},
		{"name": "tags", "type": "relation", "collectionId": "c_tags", "maxSelect": 5},
	}},
	{"id": "c_customers", "name": "customers", "fields": []map[string]any{
		{"name": "id", "type": "text"},
		{"name": "name", "type": "text"},
		{"name": "created_by", "type": "relation", "collectionId": "c_users", "maxSelect": 1},
	}},
	{"id": "c_tags", "name": "tags", "fields": []map[string]any{{"name": "label", "type": "text"}}},
	{"id": "c_users", "name": "users", "fields": []map[string]any{
		{"name": "name", "type": "text"},
		{"name": "password", "type": "password", "hidden": true},
	}},
	{"id": "c_su", "name": "_superusers", "system": true, "fields": []map[string]any{}},
}

type fakePB struct {
	queries []string // "collection?query"
	records map[string][]map[string]any
}

func newSource(t *testing.T, allowed []string) (*Source, *fakePB) {
	t.Helper()
	fake := &fakePB{records: map[string][]map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/collections/_superusers/auth-with-password":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "t"})
		case r.URL.Path == "/api/collections":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": testCollections})
		case strings.HasSuffix(r.URL.Path, "/records"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/collections/"), "/records")
			fake.queries = append(fake.queries, name+"?"+r.URL.RawQuery)
			items := fake.records[name]
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "perPage": 20, "totalItems": len(items), "items": items})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	pb := pocketbase.NewClient(srv.URL)
	if err := pb.Authenticate(context.Background(), "a@b.c", "x"); err != nil {
		t.Fatal(err)
	}
	return New(pb, datasource.NewAccess(allowed, nil), time.UTC), fake
}

func filterOf(t *testing.T, s *Source, collection, where string) (string, error) {
	t.Helper()
	var f datasource.Filter
	if err := json.Unmarshal([]byte(where), &f); err != nil {
		t.Fatal(err)
	}
	return s.filter(context.Background(), collection, f)
}

func TestTranslate(t *testing.T) {
	s, _ := newSource(t, nil)

	cases := []struct{ where, want string }{
		{`[{"field":"status","op":"=","value":"approved"}]`, `(status = 'approved')`},
		{`[{"field":"total","op":">=","value":"10.5"}]`, `(total >= 10.5)`},
		{`[{"field":"total","op":"<","value":7}]`, `(total < 7)`},
		{`[{"field":"paid","op":"=","value":"true"}]`, `(paid = true)`},
		{`[{"field":"customer_id.name","op":"contains","value":"O'Brien"}]`, `(customer_id.name ~ 'O\'Brien')`},
		{`[{"field":"status","op":"in","values":["a","b"]}]`, `(status = 'a' || status = 'b')`},
		{`[{"field":"status","op":"not_in","values":["a","b"]}]`, `(status != 'a' && status != 'b')`},
		{`[{"field":"date_time","op":"empty"}]`, `(date_time = '')`},
		{`[{"field":"total","op":"not_empty"}]`, `(total != 0)`},
		{`[{"field":"tags.label","op":"=","value":"vip"}]`, `(tags.label ?= 'vip')`},
		{`[{"field":"status","op":"=","value":"approved"},{"any":[{"field":"total","op":">","value":"5"},{"field":"paid","op":"=","value":false}]}]`,
			`(status = 'approved') && ((total > 5) || (paid = false))`},
	}
	for _, tc := range cases {
		got, err := filterOf(t, s, "orders", tc.where)
		if err != nil {
			t.Errorf("%s: %v", tc.where, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.where, got, tc.want)
		}
	}
}

func TestTranslateRejects(t *testing.T) {
	s, _ := newSource(t, []string{"orders", "customers", "tags"})

	bad := []string{
		`[{"field":"nope","op":"=","value":"x"}]`,                        // unknown field
		`[{"field":"total","op":"=","value":"ten"}]`,                     // not a number
		`[{"field":"paid","op":"=","value":"maybe"}]`,                    // not a bool
		`[{"field":"status.name","op":"=","value":"x"}]`,                 // not a relation
		`[{"field":"customer_id.created_by.name","op":"=","value":"x"}]`, // users not allowlisted
		`[{"field":"status","op":"=","value":"x') || 1=1 || ('"}]`,       // fine: escaped, see below
	}
	for _, where := range bad[:5] {
		if got, err := filterOf(t, s, "orders", where); err == nil {
			t.Errorf("%s: expected error, got %s", where, got)
		}
	}

	got, err := filterOf(t, s, "orders", bad[5])
	if err != nil || got != `(status = 'x\') || 1=1 || (\'')` {
		t.Errorf("injection attempt not escaped: %s, %v", got, err)
	}

	if _, err := filterOf(t, s, "users", `[]`); err != nil {
		t.Fatal(err) // empty filter needs no schema check
	}
	if _, err := s.Count(context.Background(), "users", nil); err == nil {
		t.Error("count on a collection outside the allowlist should fail")
	}
}

func TestCollectionsHidesSystemHiddenAndDenied(t *testing.T) {
	s, _ := newSource(t, nil)

	cols, err := s.Collections(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	names := map[string]datasource.Collection{}
	for _, c := range cols {
		names[c.Name] = c
	}
	if _, ok := names["_superusers"]; ok {
		t.Error("system collection listed")
	}
	for _, f := range names["users"].Fields {
		if f.Name == "password" {
			t.Error("hidden password field listed")
		}
	}
	var rel string
	for _, f := range names["orders"].Fields {
		if f.Name == "customer_id" {
			rel = f.Relation
		}
	}
	if rel != "customers" {
		t.Errorf("customer_id relation = %q", rel)
	}
}

func TestFindProjectsDottedFields(t *testing.T) {
	s, fake := newSource(t, nil)
	fake.records["orders"] = []map[string]any{{
		"id": "o1", "total": 12.0, "collectionName": "orders",
		"expand": map[string]any{"customer_id": map[string]any{"name": "Kofi", "email": "k@x"}},
	}}

	page, err := s.Find(context.Background(), datasource.Query{
		Collection: "orders",
		Where:      datasource.Filter{datasource.Eq("status", "approved")},
		Sort:       []datasource.Sort{{Field: "date_time", Desc: true}},
		Fields:     []string{"id", "total", "customer_id.name"},
	})
	if err != nil {
		t.Fatal(err)
	}

	item := page.Items[0]
	if item["customer_id.name"] != "Kofi" || item["total"] != 12.0 || len(item) != 3 {
		t.Errorf("item = %v", item)
	}

	q := fake.queries[len(fake.queries)-1]
	for _, want := range []string{"expand=customer_id", "sort=-date_time", "filter=%28status"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q missing %q", q, want)
		}
	}

	if _, err := s.Find(context.Background(), datasource.Query{Collection: "orders", Fields: []string{"customer_id.created_by.password"}}); err == nil {
		t.Error("reading a password through a relation should fail")
	}
}

func TestAggregateStructured(t *testing.T) {
	s, fake := newSource(t, nil)
	fake.records["orders"] = []map[string]any{
		{"total": 10.0, "date_time": "2026-11-01 23:30:00.000Z", "expand": map[string]any{"customer_id": map[string]any{"name": "A"}}},
		{"total": 5.0, "date_time": "2026-11-02 08:00:00.000Z", "expand": map[string]any{"customer_id": map[string]any{"name": "A"}}},
		{"total": 7.0, "date_time": "2026-11-02 09:00:00.000Z", "expand": map[string]any{"customer_id": map[string]any{"name": "B"}}},
	}

	res, err := s.Aggregate(context.Background(), datasource.AggQuery{
		Collection: "orders",
		Where:      datasource.Filter{datasource.Eq("status", "approved")},
		GroupBy:    []string{"customer_id.name"},
		Metrics:    []datasource.Metric{{Op: "sum", Field: "total"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Totals["sum_total"] != 22.0 || res.TotalGroups != 2 || res.Groups[0]["sum_total"] != 15.0 {
		t.Errorf("result = %+v", res)
	}

	if _, err := s.Aggregate(context.Background(), datasource.AggQuery{
		Collection: "orders",
		GroupBy:    []string{"customer_id.created_by.password"},
	}); err == nil {
		t.Error("grouping by a hidden field should fail")
	}
}
