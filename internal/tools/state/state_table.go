package state

import (
	"context"
	"fmt"

	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// tableRead is what readTable reads: up to limit rows of table on the
// database connection conn, in order of the table's unique key order, which
// its index serves.
type tableRead struct {
	conn  string
	table string
	// oneOf narrows the rows to those whose order column is one of these.
	oneOf []string
	order sortKey
	// after narrows the rows to those that follow this value of the order
	// column.
	after any
	limit uint32
}

// sortKey is a unique column of a table and the direction to read it in.
type sortKey struct {
	col string
	dir sortDirection
}

// sortDirection is the direction to read rows in.
type sortDirection uint8

// The directions.
const (
	sortAscending sortDirection = iota
	sortDescending
)

// apply orders query by k.
func (k sortKey) apply(query orm.RowQuery) orm.RowQuery {
	if k.dir == sortDescending {
		return query.OrderByDesc(k.col)
	}

	return query.OrderBy(k.col)
}

// follow keeps the rows of query that come after value in k's order.
func (k sortKey) follow(query orm.RowQuery, value any) orm.RowQuery {
	if k.dir == sortDescending {
		return query.Where(k.col, orm.Lt, value)
	}

	return query.Where(k.col, orm.Gt, value)
}

// readTable returns the rows read asks for.
func readTable(ctx context.Context, proj *laravel.Project, read tableRead) (*dbconn.Rows, error) {
	sqlDB, table, err := openTable(ctx, proj, read.conn, read.table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sqlDB.Close() }()

	return sampleRows(ctx, sqlDB, table, read)
}

// openTable opens the database connection conn and returns it with the name of
// its table, prefixed as the connection configures.
func openTable(ctx context.Context, proj *laravel.Project, conn, table string) (*dbconn.DB, string, error) {
	sqlDB, err := dbconn.OpenPinged(ctx, proj, conn)
	if err != nil {
		return nil, "", fmt.Errorf("open the database: %w", err)
	}

	return sqlDB, sqlDB.Prefix + table, nil
}

// sampleRows reads read's rows of table, already opened on sqlDB.
func sampleRows(ctx context.Context, sqlDB *dbconn.DB, table string, read tableRead) (*dbconn.Rows, error) {
	rows, err := sqlDB.Select(ctx, read.rows(table))
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", table, err)
	}

	return rows, nil
}

// rows is the query for r's rows of table, with every column: these are
// Laravel's own tables, whose columns vary by version.
func (r tableRead) rows(table string) orm.RowQuery {
	query := orm.From(table)

	if r.oneOf != nil {
		keys := make([]any, len(r.oneOf))
		for i, key := range r.oneOf {
			keys[i] = key
		}

		query = query.WhereIn(r.order.col, keys...)
	}

	if r.after != nil {
		query = r.order.follow(query, r.after)
	}

	return r.order.apply(query).Limit(int(r.limit))
}

// keys is the query for the keys of every row of table, in r's order.
func (r tableRead) keys(table string) orm.RowQuery {
	return r.order.apply(orm.From(table).Select(r.order.col))
}

func rowsToMaps(res *dbconn.Rows) []map[string]any {
	out := make([]map[string]any, 0, len(res.Values))
	for _, row := range res.Values {
		rowMap := make(map[string]any, len(res.Columns))
		for i, c := range res.Columns {
			if i < len(row) {
				rowMap[c] = row[i]
			}
		}

		out = append(out, rowMap)
	}

	return out
}
