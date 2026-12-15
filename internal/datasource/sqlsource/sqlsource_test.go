package sqlsource

import (
	"context"
	"strings"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/testmysql"
)

const testSchema = `
CREATE TABLE regions (id INT PRIMARY KEY, name VARCHAR(50));
CREATE TABLE vaults (id INT PRIMARY KEY, value VARCHAR(50));
CREATE TABLE customers (
  id INT PRIMARY KEY, name VARCHAR(100), phone VARCHAR(20), password VARCHAR(50),
  region_id INT, vault_id INT, notes TEXT,
  FOREIGN KEY (region_id) REFERENCES regions(id),
  FOREIGN KEY (vault_id) REFERENCES vaults(id));
CREATE TABLE orders (
  id INT PRIMARY KEY, customer_id INT, amount DECIMAL(10,2), status VARCHAR(20), created DATE,
  FOREIGN KEY (customer_id) REFERENCES customers(id));
INSERT INTO regions VALUES (1, 'Accra'), (2, 'Kumasi');
INSERT INTO vaults VALUES (1, 'locked');
INSERT INTO customers VALUES
  (1, 'Ama Stores', '0241', 'pw1', 1, 1, NULL),
  (2, 'Kofi & Sons', '0242', 'pw2', 2, 1, ''),
  (3, 'Esi 100%', '0243', 'pw3', 1, NULL, 'vip');
INSERT INTO orders VALUES
  (1, 1, 100.50, 'approved', '2026-11-03'),
  (2, 1, 200.00, 'approved', '2026-11-20'),
  (3, 2, 50.00, 'pending', '2026-12-01'),
  (4, 3, 75.25, 'approved', '2026-12-02');`

func newSource(t *testing.T) *Source {
	t.Helper()
	tdb := testmysql.New(t)
	tdb.Exec(t, testSchema)

	ctx := context.Background()
	db, err := Open(ctx, Options{Host: tdb.Host, Port: tdb.Port, Database: tdb.Name, User: tdb.User, Password: tdb.Password})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	access := datasource.NewAccess([]string{"regions", "customers", "orders"}, nil)
	return New(db, tdb.Name, access, time.UTC)
}

func TestCollectionsHideSensitiveAndDenied(t *testing.T) {
	s := newSource(t)
	cols, err := s.Collections(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]datasource.Collection{}
	for _, c := range cols {
		names[c.Name] = c
	}
	if _, ok := names["vaults"]; ok || len(names) != 3 {
		t.Errorf("collections = %v", names)
	}
	for _, f := range names["customers"].Fields {
		if f.Name == "password" {
			t.Error("password column listed")
		}
		if f.Name == "region_id" && f.Relation != "regions" {
			t.Errorf("region_id relation = %q", f.Relation)
		}
		if f.Name == "vault_id" && f.Relation != "" {
			t.Error("relation to a denied table advertised")
		}
	}
}

func TestFindFiltersAndRelations(t *testing.T) {
	s := newSource(t)
	ctx := context.Background()

	page, err := s.Find(ctx, datasource.Query{
		Collection: "orders",
		Where: datasource.Filter{
			datasource.Eq("status", "approved"),
			datasource.Cmp("created", ">=", "2026-11-10"),
		},
		Fields: []string{"id", "amount", "created", "customer_id.name", "customer_id.region_id.name"},
		Sort:   []datasource.Sort{{Field: "created"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("page = %+v", page)
	}
	first := page.Items[0]
	if first["customer_id.name"] != "Ama Stores" || first["customer_id.region_id.name"] != "Accra" ||
		first["amount"] != 200.0 || first["created"] != "2026-11-20" {
		t.Errorf("first = %v", first)
	}

	// Default fields: own readable columns only, no password.
	page, err = s.Find(ctx, datasource.Query{Collection: "customers", PerPage: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := page.Items[0]["password"]; ok || page.Total != 3 || len(page.Items) != 1 {
		t.Errorf("customers page = %+v", page)
	}
}

func TestFilterOperators(t *testing.T) {
	s := newSource(t)
	ctx := context.Background()
	count := func(f datasource.Filter) int {
		t.Helper()
		n, err := s.Count(ctx, "customers", f)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	cases := map[string]struct {
		f    datasource.Filter
		want int
	}{
		"contains is literal": {datasource.Filter{{Field: "name", Op: "contains", Value: "100%"}}, 1},
		"contains underscore": {datasource.Filter{{Field: "name", Op: "contains", Value: "_"}}, 0},
		"not_contains":        {datasource.Filter{{Field: "name", Op: "not_contains", Value: "Ama"}}, 2},
		"in":                  {datasource.Filter{datasource.In("id", 1.0, 3.0)}, 2},
		"not_in":              {datasource.Filter{{Field: "id", Op: "not_in", Values: []any{1.0}}}, 2},
		"empty text":          {datasource.Filter{datasource.IsEmpty("notes")}, 2},
		"not_empty":           {datasource.Filter{{Field: "notes", Op: "not_empty"}}, 1},
		"empty number":        {datasource.Filter{datasource.IsEmpty("vault_id")}, 1},
		"!= includes null":    {datasource.Filter{{Field: "vault_id", Op: "!=", Value: 1.0}}, 1},
		"any group":           {datasource.Filter{datasource.AnyOf(datasource.Eq("name", "Ama Stores"), datasource.Eq("region_id.name", "Kumasi"))}, 2},
		"injection is data":   {datasource.Filter{datasource.Eq("name", "x' OR '1'='1")}, 0},
	}
	for name, tc := range cases {
		if got := count(tc.f); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestRejectsBadPaths(t *testing.T) {
	s := newSource(t)
	ctx := context.Background()
	for _, f := range []datasource.Filter{
		{datasource.Eq("password", "pw1")},          // sensitive
		{datasource.Eq("vault_id.value", "locked")}, // denied table via relation
		{datasource.Eq("nosuch", 1.0)},              // unknown column
		{datasource.Eq("name.x", "a")},              // not a relation
		{datasource.Eq("name`; DROP TABLE x", "a")}, // invalid identifier
	} {
		if _, err := s.Count(ctx, "customers", f); err == nil {
			t.Errorf("filter %v accepted", f)
		}
	}
	if _, err := s.Count(ctx, "vaults", nil); err == nil {
		t.Error("denied table readable")
	}
}

func TestGet(t *testing.T) {
	s := newSource(t)
	rec, err := s.Get(context.Background(), "customers", "2", []string{"name", "region_id.name"})
	if err != nil {
		t.Fatal(err)
	}
	if rec["name"] != "Kofi & Sons" || rec["region_id.name"] != "Kumasi" {
		t.Errorf("rec = %v", rec)
	}
	if _, err := s.Get(context.Background(), "customers", "99", nil); err != datasource.ErrNotFound {
		t.Errorf("missing record: %v", err)
	}
}

func TestAggregate(t *testing.T) {
	s := newSource(t)
	res, err := s.Aggregate(context.Background(), datasource.AggQuery{
		Collection: "orders",
		Where:      datasource.Filter{datasource.Eq("status", "approved")},
		GroupBy:    []string{"customer_id.region_id.name", "created:month"},
		Metrics:    []datasource.Metric{{Op: "sum", Field: "amount"}, {Op: "count"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.RecordsScanned != 3 || res.Totals["sum_amount"] != 375.75 || res.Totals["count"] != 3 {
		t.Errorf("totals = %+v scanned=%d", res.Totals, res.RecordsScanned)
	}
	if res.TotalGroups != 2 {
		t.Fatalf("groups = %+v", res.Groups)
	}
	top := res.Groups[0]
	g := top["group"].(map[string]any)
	if g["customer_id.region_id.name"] != "Accra" || g["created:month"] != "2026-11" || top["sum_amount"] != 300.5 {
		t.Errorf("top group = %v", top)
	}
}

func TestSessionIsReadOnly(t *testing.T) {
	s := newSource(t)
	_, err := s.DB().Exec("UPDATE customers SET name = 'x' WHERE id = 1")
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "read") {
		t.Errorf("write through the source's connection: %v", err)
	}
}
