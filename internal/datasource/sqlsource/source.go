// Package sqlsource adapts a MySQL or MariaDB database to datasource.Source.
//
// The table and column list comes from information_schema, so the model
// can only name tables and columns that exist and are permitted; values are
// always sent as query parameters, never spliced into SQL. Foreign keys let
// dotted paths read through relations (class_id.class), as with PocketBase.
//
// Connect with a read-only database user. Open also marks every session
// read-only as a second guard.
package sqlsource

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"opk-whatsapp-ai/internal/datasource"
)

const schemaTTL = 5 * time.Minute

// Options describe a MySQL connection.
type Options struct {
	Host     string
	Port     int
	Database string
	User     string
	Password string
	// TLS is "" or "false" (no TLS), "true" (verified TLS), "skip-verify"
	// or "preferred", as in the MySQL driver.
	TLS string
}

// Open connects to MySQL and checks the connection.
func Open(ctx context.Context, o Options) (*sql.DB, error) {
	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	port := o.Port
	if port == 0 {
		port = 3306
	}
	cfg.Addr = fmt.Sprintf("%s:%d", o.Host, port)
	cfg.DBName = o.Database
	cfg.User = o.User
	cfg.Passwd = o.Password
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	// Fail fast when the server is unreachable.
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout = 60 * time.Second
	cfg.WriteTimeout = 30 * time.Second
	if o.TLS != "" {
		cfg.TLSConfig = o.TLS
	}
	// Every session is read-only, even if the user is not.
	cfg.Params = map[string]string{"transaction_read_only": "1"}

	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("configure MySQL: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to MySQL at %s: %w", cfg.Addr, err)
	}
	return db, nil
}

// Source reads one MySQL database.
type Source struct {
	db       *sql.DB
	database string
	access   *datasource.Access
	loc      *time.Location

	mu       sync.Mutex
	cached   *schema
	cachedAt time.Time
}

var _ datasource.Source = (*Source)(nil)

// New returns a Source over db, reading the tables of database that access
// permits. loc is the organization's timezone, used for the model's notes.
func New(db *sql.DB, database string, access *datasource.Access, loc *time.Location) *Source {
	if loc == nil {
		loc = time.UTC
	}
	return &Source{db: db, database: database, access: access, loc: loc}
}

// DB returns the connection, for profile-specific report tools.
func (s *Source) DB() *sql.DB { return s.db }

func (s *Source) Kind() string { return "mysql" }

func (s *Source) Health(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Source) Notes() string {
	return `Data conventions (MySQL):
- Record IDs are integers; foreign-key fields (e.g. class_id) hold the related record's id and can be followed with a dot (class_id.class).
- Dates are 'YYYY-MM-DD' and datetimes 'YYYY-MM-DD HH:MM:SS', e.g. {"field": "date", "op": ">=", "value": "2026-11-01"}.
- Missing values are null; the empty / not_empty operators match null (and '' for text).`
}

// ---- Schema --------------------------------------------------------------

type column struct {
	name     string
	dataType string // information_schema DATA_TYPE, e.g. int, varchar, date
}

type foreignKey struct {
	table  string
	column string
}

type table struct {
	name  string
	cols  map[string]column
	order []string
	pk    string
	fks   map[string]foreignKey
}

type schema struct {
	tables map[string]*table
}

func (s *Source) schema(ctx context.Context) (*schema, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cached != nil && time.Since(s.cachedAt) < schemaTTL {
		return s.cached, nil
	}
	sch, err := loadSchema(ctx, s.db, s.database)
	if err != nil {
		if s.cached != nil {
			return s.cached, nil // serve stale schema rather than fail
		}
		return nil, err
	}
	s.cached, s.cachedAt = sch, time.Now()
	return sch, nil
}

func loadSchema(ctx context.Context, db *sql.DB, database string) (*schema, error) {
	sch := &schema{tables: map[string]*table{}}

	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE, COLUMN_KEY
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, ORDINAL_POSITION`, database)
	if err != nil {
		return nil, fmt.Errorf("read MySQL columns: %w", err)
	}
	for rows.Next() {
		var tname, cname, dtype, key string
		if err := rows.Scan(&tname, &cname, &dtype, &key); err != nil {
			rows.Close()
			return nil, err
		}
		t := sch.tables[tname]
		if t == nil {
			t = &table{name: tname, cols: map[string]column{}, fks: map[string]foreignKey{}}
			sch.tables[tname] = t
		}
		t.cols[cname] = column{name: cname, dataType: strings.ToLower(dtype)}
		t.order = append(t.order, cname)
		if key == "PRI" && t.pk == "" {
			t.pk = cname
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = db.QueryContext(ctx, `
		SELECT TABLE_NAME, COLUMN_NAME, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
		FROM information_schema.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = ? AND REFERENCED_TABLE_SCHEMA = ? AND REFERENCED_TABLE_NAME IS NOT NULL`, database, database)
	if err != nil {
		return nil, fmt.Errorf("read MySQL foreign keys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tname, cname, rtable, rcol string
		if err := rows.Scan(&tname, &cname, &rtable, &rcol); err != nil {
			return nil, err
		}
		if t := sch.tables[tname]; t != nil {
			t.fks[cname] = foreignKey{table: rtable, column: rcol}
		}
	}
	return sch, rows.Err()
}

// readable reports whether a column may be read or queried.
func readable(c string) bool { return !datasource.IsSensitiveField(c) }

// ---- Source methods ------------------------------------------------------

func (s *Source) Collections(ctx context.Context) ([]datasource.Collection, error) {
	sch, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}

	var out []datasource.Collection
	for name, t := range sch.tables {
		if !s.access.Allowed(name) {
			continue
		}
		col := datasource.Collection{Name: name}
		for _, cname := range t.order {
			if !readable(cname) {
				continue
			}
			f := datasource.Field{Name: cname, Type: t.cols[cname].dataType}
			if fk, ok := t.fks[cname]; ok && s.access.Allowed(fk.table) {
				f.Relation = fk.table
			}
			col.Fields = append(col.Fields, f)
		}
		out = append(out, col)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Source) Find(ctx context.Context, q datasource.Query) (*datasource.Page, error) {
	b, err := s.newBuilder(ctx, q.Collection)
	if err != nil {
		return nil, err
	}

	fields := q.Fields
	if len(fields) == 0 {
		fields = b.ownColumns()
	}
	selects, err := b.selectList(fields)
	if err != nil {
		return nil, err
	}

	var order []string
	for _, srt := range q.Sort {
		if err := datasource.ValidatePath(srt.Field, false); err != nil {
			return nil, err
		}
		expr, _, err := b.column(srt.Field)
		if err != nil {
			return nil, err
		}
		dir := "ASC"
		if srt.Desc {
			dir = "DESC"
		}
		order = append(order, expr+" "+dir)
	}
	if len(order) == 0 && b.base.pk != "" {
		order = append(order, "t."+quoteIdent(b.base.pk)+" DESC")
	}

	where, err := b.where(q.Where)
	if err != nil {
		return nil, err
	}

	page, perPage := max(q.Page, 1), q.PerPage
	if perPage <= 0 {
		perPage = 20
	}
	perPage = min(perPage, datasource.MaxPerPage)

	from := b.from()
	total, err := s.count(ctx, from, where, b.args)
	if err != nil {
		return nil, err
	}

	query := "SELECT " + strings.Join(selects, ", ") + from + where
	if len(order) > 0 {
		query += " ORDER BY " + strings.Join(order, ", ")
	}
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", perPage, (page-1)*perPage)

	items, err := s.queryMaps(ctx, query, b.args, fields, b)
	if err != nil {
		return nil, err
	}
	return &datasource.Page{Page: page, PerPage: perPage, Total: total, Items: items}, nil
}

func (s *Source) Count(ctx context.Context, collection string, where datasource.Filter) (int, error) {
	b, err := s.newBuilder(ctx, collection)
	if err != nil {
		return 0, err
	}
	w, err := b.where(where)
	if err != nil {
		return 0, err
	}
	return s.count(ctx, b.from(), w, b.args)
}

func (s *Source) count(ctx context.Context, from, where string, args []any) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+from+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count records: %w", err)
	}
	return n, nil
}

func (s *Source) Get(ctx context.Context, collection, id string, fields []string) (map[string]any, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	b, err := s.newBuilder(ctx, collection)
	if err != nil {
		return nil, err
	}
	if b.base.pk == "" {
		return nil, fmt.Errorf("collection %q has no primary key", collection)
	}
	if len(fields) == 0 {
		fields = b.ownColumns()
	}
	selects, err := b.selectList(fields)
	if err != nil {
		return nil, err
	}

	b.args = append(b.args, id)
	query := "SELECT " + strings.Join(selects, ", ") + b.from() + " WHERE t." + quoteIdent(b.base.pk) + " = ? LIMIT 1"
	items, err := s.queryMaps(ctx, query, b.args, fields, b)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, datasource.ErrNotFound
	}
	return items[0], nil
}

// queryMaps runs query and returns each row keyed by the given paths.
func (s *Source) queryMaps(ctx context.Context, query string, args []any, paths []string, b *builder) ([]map[string]any, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", b.base.name, err)
	}
	defer rows.Close()

	types := make([]string, len(paths))
	for i, p := range paths {
		_, types[i], _ = b.column(p)
	}

	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(paths))
		ptrs := make([]any, len(paths))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		rec := make(map[string]any, len(paths))
		for i, p := range paths {
			rec[p] = convert(vals[i], types[i])
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, nil
}
