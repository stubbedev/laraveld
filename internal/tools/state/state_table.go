package state

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/stubbedev/laraveld/internal/charset"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// isIdentifier reports whether name is safe to write into SQL as it is.
func isIdentifier(name string) bool { return charset.Only(name, charset.Word) }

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
	limit int
}

// sortKey is a unique column of a table and the direction to read it in.
type sortKey struct {
	col string
	dir sortDirection
}

// sortDirection is an SQL ORDER BY direction.
type sortDirection string

// The ORDER BY directions.
const (
	sortAscending  sortDirection = "ASC"
	sortDescending sortDirection = "DESC"
)

// follows is the SQL operator a value that comes after another satisfies.
func (d sortDirection) follows() string {
	if d == sortDescending {
		return "<"
	}

	return ">"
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
// its table, prefixed as the connection configures. The name is validated against
// isIdentifier, since it can't be bound as a parameter.
func openTable(ctx context.Context, proj *laravel.Project, conn, table string) (*dbconn.DB, string, error) {
	sqlDB, err := dbconn.OpenPinged(ctx, proj, conn)
	if err != nil {
		return nil, "", fmt.Errorf("open the database: %w", err)
	}

	table = sqlDB.Prefix + table
	if !isIdentifier(table) {
		_ = sqlDB.Close()

		return nil, "", fmt.Errorf("%w table name %q", errStateUnsafeName, table)
	}

	return sqlDB, table, nil
}

// rowCount is how many rows a table holds, counted up to a limit: capped
// when it holds more than rows.
type rowCount struct {
	rows   int
	capped bool
}

// countRows is how many rows table, already opened on sqlDB, holds, counting
// no further than limit rows in order.
func countRows(ctx context.Context, sqlDB *dbconn.DB, table string, order sortKey, limit int) (rowCount, error) {
	query, err := countQuery(sqlDB.Driver, table, order, limit)
	if err != nil {
		return rowCount{}, err
	}

	var total int

	err = sqlDB.QueryRowContext(ctx, query).Scan(&total)
	if err != nil {
		return rowCount{}, fmt.Errorf("count rows in %s: %w", table, err)
	}

	return rowCount{rows: min(total, limit), capped: total > limit}, nil
}

// countQuery is the statement that counts table's rows up to one past limit,
// reading them in order.
func countQuery(driver dbconn.Driver, table string, order sortKey, limit int) (string, error) {
	err := checkColumns(order.col)
	if err != nil {
		return "", err
	}

	return "SELECT COUNT(*) FROM (SELECT 1 FROM " + table + " ORDER BY " + orderTerm(driver, order) +
		" LIMIT " + strconv.Itoa(limit+1) + ") AS counted", nil
}

// sampleRows reads read's rows of table, already opened on sqlDB.
func sampleRows(ctx context.Context, sqlDB *dbconn.DB, table string, read tableRead) (*dbconn.Rows, error) {
	query, args, err := sampleQuery(sqlDB.Driver, table, read)
	if err != nil {
		return nil, err
	}

	rows, err := dbconn.Query(ctx, sqlDB, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", table, err)
	}

	return rows, nil
}

// sampleQuery is the statement and arguments that read read's rows of table.
func sampleQuery(driver dbconn.Driver, table string, read tableRead) (string, []any, error) {
	err := checkColumns(read.order.col)
	if err != nil {
		return "", nil, err
	}

	var (
		where      string
		conditions []string
		args       []any
	)

	column := driver.QuoteIdent(read.order.col)

	if read.oneOf != nil {
		conditions = append(conditions, column+" IN ("+dbconn.Placeholders(len(read.oneOf))+")")

		for _, value := range read.oneOf {
			args = append(args, value)
		}
	}

	if read.after != nil {
		conditions = append(conditions, column+" "+read.order.dir.follows()+" ?")
		args = append(args, read.after)
	}

	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	// Every column: these are Laravel's own tables, whose columns vary by version.
	//nolint:unqueryvet // table is validated by isIdentifier; the full row is what the state tool shows
	query := "SELECT * FROM " + table + where + " ORDER BY " + orderTerm(driver, read.order) +
		" LIMIT " + strconv.Itoa(read.limit)

	return driver.Rebind(query), args, nil
}

// checkColumns refuses the column names isIdentifier does not accept, since they
// can't be bound as parameters.
func checkColumns(cols ...string) error {
	for _, col := range cols {
		if !isIdentifier(col) {
			return fmt.Errorf("%w column name %q", errStateUnsafeName, col)
		}
	}

	return nil
}

// orderTerm is the ORDER BY term that reads by key.
func orderTerm(driver dbconn.Driver, key sortKey) string {
	return driver.QuoteIdent(key.col) + " " + string(key.dir)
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
