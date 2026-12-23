package database

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// queryReadOnly reads the rows of a db_query statement that are in window,
// inside a read-only transaction that is always rolled back, so the database
// itself backs up checkReadOnlyQuery: MySQL and Postgres reject writes in a
// READ ONLY transaction, and SQLite (whose driver ignores TxOptions.ReadOnly)
// gets query_only set on the connection instead.
func queryReadOnly(
	ctx context.Context, sqlDB *dbconn.DB, query string, window dbconn.Window,
) (*dbconn.Rows, error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire database connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if sqlDB.Driver == dbconn.MySQL {
		err = checkSessionEscapes(ctx, conn, query)
		if err != nil {
			return nil, err
		}
	}

	if sqlDB.Driver == dbconn.SQLite {
		_, err = conn.ExecContext(ctx, "PRAGMA query_only = ON")
		if err != nil {
			return nil, fmt.Errorf("make sqlite connection read-only: %w", err)
		}
		// The connection goes back to the pool on Close; don't leave it
		// read-only for whoever takes it next.
		defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA query_only = OFF") }()
	}

	readTx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelDefault, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read-only transaction: %w", err)
	}

	defer func() { _ = readTx.Rollback() }()

	rows, err := dbconn.QueryWindow(ctx, readTx, window, query)
	if err != nil {
		return nil, fmt.Errorf("query the database: %w", err)
	}

	return rows, nil
}

// checkSessionEscapes runs checkStringEscapes with the sql_mode of conn, the
// session that will run query.
func checkSessionEscapes(ctx context.Context, conn *sql.Conn, query string) error {
	var sqlMode string

	err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&sqlMode)
	if err != nil {
		return fmt.Errorf("read the session's sql_mode: %w", err)
	}

	return checkStringEscapes(query, sqlMode)
}

// schemaQuery is one introspection statement and the arguments it binds.
type schemaQuery struct {
	text string
	args []any
}

// listTablesQuery is the statement listing the schema's tables for a driver.
func listTablesQuery(driver dbconn.Driver, schema string) schemaQuery {
	switch driver {
	case dbconn.MySQL:
		return schemaQuery{
			text: "SELECT table_name FROM information_schema.tables WHERE table_schema = ? ORDER BY table_name",
			args: []any{schema},
		}
	case dbconn.PgSQL:
		return schemaQuery{
			text: "SELECT table_name FROM information_schema.tables " +
				"WHERE table_schema = $1 AND table_type='BASE TABLE' ORDER BY table_name",
			args: []any{schema},
		}
	case dbconn.SQLite:
		return schemaQuery{
			text: "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name",
			args: nil,
		}
	default:
		// dbconn.Open only hands out the drivers above.
		return schemaQuery{text: "", args: nil}
	}
}

// listTables returns table names for the connection's schema.
func listTables(ctx context.Context, sqlDB *dbconn.DB) ([]string, error) {
	query := listTablesQuery(sqlDB.Driver, sqlDB.Schema)

	res, err := dbconn.Query(ctx, sqlDB, query.text, query.args...)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}

	out := make([]string, 0, len(res.Values))
	for _, r := range res.Values {
		out = append(out, fmt.Sprint(r[0]))
	}

	return out, nil
}

type tableDetail struct {
	Table       string          `json:"table"`
	Columns     []dbconn.Record `json:"columns"`
	Indexes     []dbconn.Record `json:"indexes,omitempty"`
	ForeignKeys []dbconn.Record `json:"foreign_keys,omitempty"`
}

// tableQueries are the statements describeTable runs for one table.
type tableQueries struct {
	columns, indexes, foreignKeys schemaQuery
}

func mysqlTableQueries(schema, table string) tableQueries {
	args := []any{schema, table}

	return tableQueries{
		columns: schemaQuery{
			text: "SELECT column_name, column_type, is_nullable, column_default, column_key, extra " +
				"FROM information_schema.columns WHERE table_schema=? AND table_name=? ORDER BY ordinal_position",
			args: args,
		},
		indexes: schemaQuery{
			text: "SELECT index_name, column_name, non_unique, seq_in_index " +
				"FROM information_schema.statistics WHERE table_schema=? AND table_name=? " +
				"ORDER BY index_name, seq_in_index",
			args: args,
		},
		foreignKeys: schemaQuery{
			text: "SELECT column_name, referenced_table_name, referenced_column_name " +
				"FROM information_schema.key_column_usage " +
				"WHERE table_schema=? AND table_name=? AND referenced_table_name IS NOT NULL",
			args: args,
		},
	}
}

func pgsqlTableQueries(schema, table string) tableQueries {
	args := []any{schema, table}

	return tableQueries{
		columns: schemaQuery{
			text: "SELECT column_name, data_type, is_nullable, column_default " +
				"FROM information_schema.columns WHERE table_schema=$1 AND table_name=$2 ORDER BY ordinal_position",
			args: args,
		},
		indexes: schemaQuery{
			text: "SELECT indexname, indexdef FROM pg_indexes " +
				"WHERE schemaname=$1 AND tablename=$2 ORDER BY indexname",
			args: args,
		},
		foreignKeys: schemaQuery{
			text: `SELECT kcu.column_name, ccu.table_name AS referenced_table, ccu.column_name AS referenced_column
FROM information_schema.table_constraints tc
JOIN information_schema.key_column_usage kcu
  ON tc.constraint_name=kcu.constraint_name AND tc.table_schema=kcu.table_schema
JOIN information_schema.constraint_column_usage ccu
  ON ccu.constraint_name=tc.constraint_name AND ccu.table_schema=tc.table_schema
WHERE tc.constraint_type='FOREIGN KEY' AND tc.table_schema=$1 AND tc.table_name=$2`,
			args: args,
		},
	}
}

func sqliteTableQueries(table string) tableQueries {
	args := []any{table}

	return tableQueries{
		columns: schemaQuery{
			text: `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY cid`,
			args: args,
		},
		indexes: schemaQuery{
			text: `SELECT il.name AS index_name, ii.name AS column_name, il."unique", ii.seqno
FROM pragma_index_list(?) il JOIN pragma_index_info(il.name) ii ORDER BY il.name, ii.seqno`,
			args: args,
		},
		foreignKeys: schemaQuery{
			text: `SELECT "from" AS column_name, "table" AS referenced_table, "to" AS referenced_column
FROM pragma_foreign_key_list(?) ORDER BY id, seq`,
			args: args,
		},
	}
}

func describeTableQueries(driver dbconn.Driver, schema, table string) tableQueries {
	switch driver {
	case dbconn.MySQL:
		return mysqlTableQueries(schema, table)
	case dbconn.PgSQL:
		return pgsqlTableQueries(schema, table)
	case dbconn.SQLite:
		return sqliteTableQueries(table)
	default:
		// dbconn.Open only hands out the drivers above.
		empty := schemaQuery{text: "", args: nil}

		return tableQueries{columns: empty, indexes: empty, foreignKeys: empty}
	}
}

// describeTable returns columns, indexes, and foreign keys for one table.
// Columns is empty when there is no such table.
func describeTable(ctx context.Context, sqlDB *dbconn.DB, table string) (tableDetail, error) {
	queries := describeTableQueries(sqlDB.Driver, sqlDB.Schema, table)
	detail := tableDetail{Table: table, Columns: nil, Indexes: nil, ForeignKeys: nil}

	for _, part := range []struct {
		name  string
		query schemaQuery
		into  *[]dbconn.Record
	}{
		{name: "columns", query: queries.columns, into: &detail.Columns},
		{name: "indexes", query: queries.indexes, into: &detail.Indexes},
		{name: "foreign keys", query: queries.foreignKeys, into: &detail.ForeignKeys},
	} {
		rows, err := dbconn.Query(ctx, sqlDB, part.query.text, part.query.args...)
		if err != nil {
			return tableDetail{}, fmt.Errorf("read the %s of %s: %w", part.name, table, err)
		}

		// MySQL 8 names information_schema columns in upper case.
		for i, column := range rows.Columns {
			rows.Columns[i] = strings.ToLower(column)
		}

		*part.into = rows.Records()
	}

	return detail, nil
}

var errNoSuchTable = errors.New("no such table")

// describeNamed describes table, as named or with the connection's prefix.
func describeNamed(ctx context.Context, sqlDB *dbconn.DB, table string) (tableDetail, error) {
	for _, name := range slices.Compact([]string{table, sqlDB.Prefix + table}) {
		detail, err := describeTable(ctx, sqlDB, name)
		if err != nil || len(detail.Columns) > 0 {
			return detail, err
		}
	}

	tables, err := listTables(ctx, sqlDB)
	if err != nil {
		return tableDetail{}, err
	}

	similar := similarNames(tables, table)
	if len(similar) == 0 {
		return tableDetail{}, fmt.Errorf("%w: %s; omit `table` to list all %d", errNoSuchTable, table, len(tables))
	}

	return tableDetail{}, fmt.Errorf("%w: %s; similar: %s", errNoSuchTable, table, strings.Join(similar, ", "))
}

// maxSimilar caps the names an error suggests.
const maxSimilar = 10

// similarNames are the names that share a word with name, which also matches as
// its singular, the shortest first: those have the least besides the word.
func similarNames(names []string, name string) []string {
	var words []string

	for word := range strings.SplitSeq(strings.ToLower(name), "_") {
		if word = strings.TrimSuffix(word, "s"); word != "" {
			words = append(words, word)
		}
	}

	var similar []string

	for _, candidate := range names {
		if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(candidate, word) }) {
			similar = append(similar, candidate)
		}
	}

	slices.SortStableFunc(similar, func(a, b string) int { return cmp.Compare(len(a), len(b)) })

	return similar[:min(len(similar), maxSimilar)]
}
