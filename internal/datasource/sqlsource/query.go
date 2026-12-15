package sqlsource

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"opk-whatsapp-ai/internal/datasource"
)

// builder assembles one SELECT over a base table (alias t), adding a LEFT
// JOIN for each foreign key a dotted path follows. Every identifier comes
// from the schema; every value is a ? parameter.
type builder struct {
	sch    *schema
	access *datasource.Access
	base   *table

	joins   []string
	aliases map[string]string // path prefix ("class_id.teacher_id") -> alias
	args    []any
}

func (s *Source) newBuilder(ctx context.Context, collection string) (*builder, error) {
	if err := s.access.Check(collection); err != nil {
		return nil, err
	}
	sch, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}
	t := sch.tables[collection]
	if t == nil {
		return nil, fmt.Errorf("unknown collection %q; call list_collections to see available collections", collection)
	}
	return &builder{sch: sch, access: s.access, base: t, aliases: map[string]string{}}, nil
}

func quoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// ownColumns lists the base table's readable columns.
func (b *builder) ownColumns() []string {
	var cols []string
	for _, c := range b.base.order {
		if readable(c) {
			cols = append(cols, c)
		}
	}
	return cols
}

// column resolves a dotted path to a SQL expression and the column's data
// type, adding joins as needed and checking every table it reaches.
func (b *builder) column(path string) (string, string, error) {
	segs := strings.Split(path, ".")
	cur, alias := b.base, "t"

	for i, seg := range segs {
		if !readable(seg) {
			return "", "", fmt.Errorf("field %q cannot be used", path)
		}
		col, ok := cur.cols[seg]
		if !ok {
			return "", "", fmt.Errorf("unknown field %q on collection %q; call list_collections to see its fields", seg, cur.name)
		}
		if i == len(segs)-1 {
			return alias + "." + quoteIdent(col.name), col.dataType, nil
		}

		fk, ok := cur.fks[seg]
		if !ok {
			return "", "", fmt.Errorf("%q in %q is not a relation field, so it cannot be followed with a dot", seg, path)
		}
		if !b.access.Allowed(fk.table) {
			return "", "", fmt.Errorf("%q leads to a collection that is not permitted", path)
		}
		next := b.sch.tables[fk.table]
		if next == nil {
			return "", "", fmt.Errorf("%q leads to an unknown collection", path)
		}

		prefix := strings.Join(segs[:i+1], ".")
		nextAlias, ok := b.aliases[prefix]
		if !ok {
			nextAlias = fmt.Sprintf("j%d", len(b.aliases)+1)
			b.aliases[prefix] = nextAlias
			b.joins = append(b.joins, fmt.Sprintf(" LEFT JOIN %s %s ON %s.%s = %s.%s",
				quoteIdent(next.name), nextAlias, nextAlias, quoteIdent(fk.column), alias, quoteIdent(seg)))
		}
		cur, alias = next, nextAlias
	}
	return "", "", fmt.Errorf("invalid field path %q", path)
}

func (b *builder) selectList(paths []string) ([]string, error) {
	out := make([]string, len(paths))
	for i, p := range paths {
		if err := datasource.ValidatePath(p, false); err != nil {
			return nil, err
		}
		expr, _, err := b.column(p)
		if err != nil {
			return nil, err
		}
		out[i] = expr
	}
	return out, nil
}

// from returns the FROM clause with the joins added so far. Call it after
// every column has been resolved.
func (b *builder) from() string {
	return " FROM " + quoteIdent(b.base.name) + " t" + strings.Join(b.joins, "")
}

// where translates a structured filter into " WHERE ..." (or "").
func (b *builder) where(f datasource.Filter) (string, error) {
	if len(f) == 0 {
		return "", nil
	}
	if err := f.Validate(); err != nil {
		return "", err
	}

	var parts []string
	for _, c := range f {
		if len(c.Any) > 0 {
			var alts []string
			for _, sub := range c.Any {
				s, err := b.condition(sub)
				if err != nil {
					return "", err
				}
				alts = append(alts, s)
			}
			parts = append(parts, "("+strings.Join(alts, " OR ")+")")
			continue
		}
		s, err := b.condition(c)
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	return " WHERE " + strings.Join(parts, " AND "), nil
}

func isText(dataType string) bool {
	switch dataType {
	case "char", "varchar", "tinytext", "text", "mediumtext", "longtext", "enum", "set":
		return true
	}
	return false
}

func (b *builder) condition(c datasource.Condition) (string, error) {
	expr, dtype, err := b.column(c.Field)
	if err != nil {
		return "", err
	}

	switch c.Op {
	case datasource.OpEmpty:
		if isText(dtype) {
			return "(" + expr + " IS NULL OR " + expr + " = '')", nil
		}
		return expr + " IS NULL", nil
	case datasource.OpNotEmpty:
		if isText(dtype) {
			return "(" + expr + " IS NOT NULL AND " + expr + " <> '')", nil
		}
		return expr + " IS NOT NULL", nil
	case datasource.OpIn, datasource.OpNotIn:
		vals := c.InValues()
		marks := make([]string, len(vals))
		for i, v := range vals {
			marks[i] = "?"
			b.args = append(b.args, param(v))
		}
		if c.Op == datasource.OpIn {
			return expr + " IN (" + strings.Join(marks, ", ") + ")", nil
		}
		return "(" + expr + " IS NULL OR " + expr + " NOT IN (" + strings.Join(marks, ", ") + "))", nil
	case datasource.OpContains, datasource.OpNotContains:
		b.args = append(b.args, "%"+escapeLike(fmt.Sprint(c.Value))+"%")
		if c.Op == datasource.OpContains {
			return expr + " LIKE ?", nil
		}
		return "(" + expr + " IS NULL OR " + expr + " NOT LIKE ?)", nil
	case datasource.OpEq:
		b.args = append(b.args, param(c.Value))
		return expr + " = ?", nil
	case datasource.OpNeq:
		b.args = append(b.args, param(c.Value))
		return "NOT (" + expr + " <=> ?)", nil
	case datasource.OpGt, datasource.OpGte, datasource.OpLt, datasource.OpLte:
		b.args = append(b.args, param(c.Value))
		return expr + " " + c.Op + " ?", nil
	}
	return "", fmt.Errorf("unsupported operator %q", c.Op)
}

// param converts a filter value to a SQL parameter.
func param(v any) any {
	switch t := v.(type) {
	case bool:
		if t {
			return 1
		}
		return 0
	case json.Number:
		return t.String()
	}
	return v
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// convert turns a scanned value into a JSON-friendly one.
func convert(v any, dataType string) any {
	switch t := v.(type) {
	case nil:
		return nil
	case []byte:
		s := string(t)
		switch dataType {
		case "decimal", "float", "double":
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return f
			}
		}
		return s
	case time.Time:
		if dataType == "date" {
			return t.Format("2006-01-02")
		}
		return t.Format("2006-01-02 15:04:05")
	case float32:
		return float64(t)
	}
	return v
}
