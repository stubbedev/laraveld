package database

import (
	"context"
	"database/sql"

	"github.com/stubbedev/storm/orm"
	"github.com/stubbedev/storm/schema"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// nameColumn names a column, an index or a foreign key itself.
const nameColumn = "name"

// columnsKey names the columns of a table, an index or a foreign key.
const columnsKey = "columns"

// tableReader reads what conn, a connection of db, tells of table. MySQL and
// Postgres tell more of a column and an index than storm's schema does; SQLite
// has no views to query for it.
type tableReader struct {
	db    *dbconn.DB
	conn  *sql.Conn
	table string
}

func (r tableReader) columns(ctx context.Context) (*dbconn.Rows, error) {
	if r.db.Driver == dbconn.SQLite {
		return r.sqliteColumns(ctx)
	}

	described := []string{"column_name", "data_type", "is_nullable", "column_default"}
	if r.db.Driver == dbconn.MySQL {
		described = []string{"column_name", "column_type", "is_nullable", "column_default", "column_key", "extra"}
	}

	return r.view(ctx, r.about(columnsKey).Select(described...).OrderBy("ordinal_position"))
}

func (r tableReader) indexes(ctx context.Context) (*dbconn.Rows, error) {
	if r.db.Driver == dbconn.SQLite {
		return r.sqliteIndexes(ctx)
	}

	query := orm.From("pg_indexes").
		Select("indexname", "indexdef").
		Where("schemaname", orm.Eq, r.db.Schema).
		Where("tablename", orm.Eq, r.table).
		OrderBy("indexname")
	if r.db.Driver == dbconn.MySQL {
		query = r.about("statistics").
			Select("index_name", "column_name", "non_unique", "seq_in_index").
			OrderBy("index_name").OrderBy("seq_in_index")
	}

	return r.view(ctx, query)
}

func (r tableReader) view(ctx context.Context, query orm.RowQuery) (*dbconn.Rows, error) {
	return r.db.Driver.Select(ctx, r.conn, query) //nolint:wrapcheck // describeTable says what was read
}

// about selects the rows of a view of information_schema about the table.
func (r tableReader) about(view string) orm.RowQuery {
	return orm.From("information_schema."+view).
		Where(tableSchemaColumn, orm.Eq, r.db.Schema).
		Where(tableNameColumn, orm.Eq, r.table)
}

func (r tableReader) sqliteColumns(ctx context.Context) (*dbconn.Rows, error) {
	ctx, name := r.db.Driver.Bind(ctx, r.conn)

	columns, err := schema.On(name).GetColumns(ctx, r.table)

	rows := &dbconn.Rows{
		Columns: []string{nameColumn, "type", "nullable", "default_value", "auto_increment"},
		Values:  nil,
		More:    false,
	}
	for _, column := range columns {
		rows.Values = append(rows.Values,
			[]any{column.Name, column.Type, column.Nullable, column.Default, column.AutoIncrement})
	}

	return rows, err //nolint:wrapcheck // describeTable says what was read
}

func (r tableReader) sqliteIndexes(ctx context.Context) (*dbconn.Rows, error) {
	ctx, name := r.db.Driver.Bind(ctx, r.conn)

	indexes, err := schema.On(name).GetIndexes(ctx, r.table)

	rows := &dbconn.Rows{Columns: []string{nameColumn, columnsKey, "unique", "primary"}, Values: nil, More: false}
	for _, index := range indexes {
		rows.Values = append(rows.Values, []any{index.Name, index.Columns, index.Unique, index.Primary})
	}

	return rows, err //nolint:wrapcheck // describeTable says what was read
}

func (r tableReader) foreignKeys(ctx context.Context) (*dbconn.Rows, error) {
	ctx, name := r.db.Driver.Bind(ctx, r.conn)

	keys, err := schema.On(name).GetForeignKeys(ctx, r.table)

	rows := &dbconn.Rows{
		Columns: []string{nameColumn, columnsKey, "foreign_table", "foreign_columns", "on_update", "on_delete"},
		Values:  nil, More: false,
	}
	for _, key := range keys {
		rows.Values = append(rows.Values,
			[]any{key.Name, key.Columns, key.ForeignTable, key.ForeignColumns, key.OnUpdate, key.OnDelete})
	}

	return rows, err //nolint:wrapcheck // describeTable says what was read
}
