package dbconn

import (
	"context"
	"database/sql"
	"fmt"
	"math"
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

// Select is the rows of query on db, in the form QueryWindow gives them.
func (db *DB) Select(ctx context.Context, query orm.RowQuery) (*Rows, error) {
	return db.Driver.Select(ctx, db, query)
}

// Select is the rows of query on database, a server of d's.
func (d Driver) Select(ctx context.Context, database Queryer, query orm.RowQuery) (*Rows, error) {
	text, args, err := d.SQL(query)
	if err != nil {
		return nil, err
	}

	return readRows(ctx, database, Window{Skip: 0, Limit: math.MaxInt}, text, args...)
}

// Count is how many rows a query has, counted up to a limit: Capped when it
// has more than Rows.
type Count struct {
	Rows   uint64
	Capped bool
}

// CountUpTo counts the rows of query, reading no more than one past limit.
func (db *DB) CountUpTo(ctx context.Context, limit uint32, query orm.RowQuery) (Count, error) {
	found, err := db.Select(ctx, query.Limit(int(limit)+1))
	if err != nil {
		return Count{}, err
	}

	total := uint64(len(found.Values))

	return Count{Rows: min(total, uint64(limit)), Capped: total > uint64(limit)}, nil
}
