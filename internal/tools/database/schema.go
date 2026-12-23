package database

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// queryReadOnly reads the rows of a db_query statement that are in window,
// inside a read-only transaction that is always rolled back, so the database
// itself backs up checkReadOnlyQuery: MySQL and Postgres reject writes in a
// READ ONLY transaction, and SQLite, whose driver ignores TxOptions.ReadOnly,
// does on every connection of dbconn.OpenReadOnly.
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

// sessionVariables is the view with the variables of the session: MySQL has it
// in performance_schema, MariaDB in information_schema.
const sessionVariables = "session_variables"

// checkSessionEscapes runs checkStringEscapes with the sql_mode of conn, the
// session that will run query. Without a backslash no mode matters.
func checkSessionEscapes(ctx context.Context, conn *sql.Conn, query string) error {
	if !strings.Contains(query, `\`) {
		return nil
	}

	schemas, err := dbconn.MySQL.Select(ctx, conn, orm.From("information_schema.tables").
		Select(tableSchemaColumn).
		WhereIn(tableSchemaColumn, "performance_schema", "information_schema").
		Where(tableNameColumn, orm.Eq, sessionVariables).
		OrderByDesc(tableSchemaColumn))
	if err != nil {
		return fmt.Errorf("find the session's variables: %w", err)
	}

	if len(schemas.Values) == 0 {
		return errNoSessionVariables
	}

	modes, err := dbconn.MySQL.Select(ctx, conn, orm.From(fmt.Sprint(schemas.Values[0][0])+"."+sessionVariables).
		Select("variable_value").
		Where("variable_name", orm.Eq, "sql_mode"))
	if err != nil {
		return fmt.Errorf("read the session's sql_mode: %w", err)
	}

	if len(modes.Values) == 0 {
		return errNoSessionVariables
	}

	return checkStringEscapes(query, fmt.Sprint(modes.Values[0][0]))
}

var errNoSessionVariables = errors.New("the server does not tell the session's sql_mode")

// listTablesQuery lists the schema's tables for a driver.
func listTablesQuery(driver dbconn.Driver, schema string) orm.RowQuery {
	if driver == dbconn.SQLite {
		return orm.From("sqlite_master").
			Select(nameColumn).
			Where("type", orm.Eq, "table").
			Where(nameColumn, orm.NotLike, orm.EscapeLike("sqlite_")+"%").
			OrderBy(nameColumn)
	}

	tables := orm.From("information_schema.tables").
		Select(tableNameColumn).
		Where(tableSchemaColumn, orm.Eq, schema).
		OrderBy(tableNameColumn)
	if driver == dbconn.PgSQL {
		return tables.Where("table_type", orm.Eq, "BASE TABLE")
	}

	return tables
}

// listTables returns table names for the connection's schema.
func listTables(ctx context.Context, sqlDB *dbconn.DB) ([]string, error) {
	res, err := sqlDB.Select(ctx, listTablesQuery(sqlDB.Driver, sqlDB.Schema))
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

// The columns of information_schema that name a table.
const (
	tableSchemaColumn = "table_schema"
	tableNameColumn   = "table_name"
)

// describeTable returns columns, indexes, and foreign keys for one table.
// Columns is empty when there is no such table.
func describeTable(ctx context.Context, sqlDB *dbconn.DB, table string) (tableDetail, error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return tableDetail{}, fmt.Errorf("acquire database connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	reader := tableReader{db: sqlDB, conn: conn, table: table}
	detail := tableDetail{Table: table, Columns: nil, Indexes: nil, ForeignKeys: nil}

	for _, part := range []struct {
		name string
		read func(context.Context) (*dbconn.Rows, error)
		into *[]dbconn.Record
	}{
		{name: columnsKey, read: reader.columns, into: &detail.Columns},
		{name: "indexes", read: reader.indexes, into: &detail.Indexes},
		{name: "foreign keys", read: reader.foreignKeys, into: &detail.ForeignKeys},
	} {
		rows, err := part.read(ctx)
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
