package dbconn

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	"github.com/stubbedev/storm/orm"
)

// registerDialects names a storm connection after each driver. They hold no
// database: Bind gives them one for a context, and SQL only their dialect.
//
//nolint:gochecknoglobals // storm keeps its connections in a registry of the process
var registerDialects = sync.OnceFunc(func() {
	for driver, dialect := range map[Driver]orm.Dialect{
		MySQL: orm.MySQL, PgSQL: orm.Postgres, SQLite: orm.SQLite,
	} {
		orm.AddConnection(string(driver), nil, dialect)
	}
})

// Bind returns a context in which storm's queries on the connection it names
// run on conn, in d's dialect.
func (d Driver) Bind(ctx context.Context, conn *sql.Conn) (context.Context, string) {
	registerDialects()

	return orm.WithConn(ctx, string(d), conn), string(d)
}

// SQL is query's statement in d's dialect and its arguments.
func (d Driver) SQL(query orm.RowQuery) (string, []any, error) {
	registerDialects()

	text, args, err := query.On(string(d)).ToSQL()
	if err != nil {
		return "", nil, fmt.Errorf("build a %s query: %w", d, err)
	}

	return text, args, nil
}

// Select is the rows of query on db, as Query returns them.
func (db *DB) Select(ctx context.Context, query orm.RowQuery) (*Rows, error) {
	text, args, err := db.Driver.SQL(query)
	if err != nil {
		return nil, err
	}

	return Query(ctx, db, text, args...)
}

// Count is how many rows a query has, counted up to a limit: Capped when it
// has more than Rows.
type Count struct {
	Rows   uint64
	Capped bool
}

// CountSQL is the statement that counts the rows of query up to one past limit.
func (d Driver) CountSQL(limit uint32, query orm.RowQuery) (string, []any, error) {
	text, args, err := d.SQL(query.Limit(int(limit) + 1))
	if err != nil {
		return "", nil, err
	}

	return "SELECT COUNT(*) FROM (" + text + ") AS counted", args, nil
}

// CountUpTo counts the rows of query, reading no more than one past limit.
func (db *DB) CountUpTo(ctx context.Context, limit uint32, query orm.RowQuery) (Count, error) {
	text, args, err := db.Driver.CountSQL(limit, query)
	if err != nil {
		return Count{}, err
	}

	var total uint64

	err = db.QueryRowContext(ctx, text, args...).Scan(&total)
	if err != nil {
		return Count{}, fmt.Errorf("count rows: %w", err)
	}

	return Count{Rows: min(total, uint64(limit)), Capped: total > uint64(limit)}, nil
}
