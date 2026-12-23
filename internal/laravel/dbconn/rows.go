package dbconn

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Rows is the result of any query: its columns and the value of each in every
// row. More reports that the query had further rows, which were not read.
type Rows struct {
	Columns []string
	Values  [][]any
	More    bool
}

// Queryer is what Query reads through: a *sql.DB, *sql.Conn or *sql.Tx.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Query runs an arbitrary SQL query and returns its rows, with NULLs as nil,
// []byte as strings and times as the database writes them.
func Query(ctx context.Context, db Queryer, query string, args ...any) (*Rows, error) {
	return readRows(ctx, db, Window{Skip: 0, Limit: math.MaxInt}, query, args...)
}

// Window is which rows of a result to read: Limit rows after the first Skip.
type Window struct {
	Skip  uint64
	Limit int
}

// QueryWindow is Query for the rows in window.
func QueryWindow(ctx context.Context, db Queryer, window Window, query string) (*Rows, error) {
	return readRows(ctx, db, window, query)
}

func readRows(ctx context.Context, db Queryer, window Window, query string, args ...any) (*Rows, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("run query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("read result columns: %w", err)
	}

	res := &Rows{Columns: columnNames(types), Values: nil, More: false}

	for skipped := uint64(0); skipped < window.Skip && rows.Next(); skipped++ {
		continue
	}

	for rows.Next() {
		if len(res.Values) == window.Limit {
			res.More = true

			break
		}

		row, scanErr := scanRow(rows, types)
		if scanErr != nil {
			return nil, scanErr
		}

		res.Values = append(res.Values, row)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read result rows: %w", err)
	}

	return res, nil
}

// columnNames are the names of a result's columns, a repeated one numbered
// from its second appearance.
func columnNames(types []*sql.ColumnType) []string {
	names := make([]string, len(types))
	seen := make(map[string]int, len(types))

	for index, column := range types {
		name := column.Name()
		seen[name]++

		if seen[name] > 1 {
			name += "_" + strconv.Itoa(seen[name])
		}

		names[index] = name
	}

	return names
}

// scanRow reads the current row.
func scanRow(rows *sql.Rows, types []*sql.ColumnType) ([]any, error) {
	raw := make([]any, len(types))

	ptrs := make([]any, len(types))
	for i := range raw {
		ptrs[i] = &raw[i]
	}

	err := rows.Scan(ptrs...)
	if err != nil {
		return nil, fmt.Errorf("scan result row: %w", err)
	}

	for index, value := range raw {
		raw[index] = readable(value, types[index].DatabaseTypeName())
	}

	return raw, nil
}

// readable is value, of a column of type databaseType, as JSON should show it.
func readable(value any, databaseType string) any {
	switch typed := value.(type) {
	case []byte:
		return string(typed)
	case time.Time:
		return typed.Format(timeLayout(databaseType))
	default:
		return value
	}
}

// The column types whose times are not a plain date and time.
const (
	typeDate        = "DATE"
	typeTimestampTZ = "TIMESTAMPTZ"
)

// timeLayout is how a column of type databaseType writes a time. Only a type
// that stores a zone shows one: drivers read the others as UTC, which the app
// may not have meant.
func timeLayout(databaseType string) string {
	switch strings.ToUpper(databaseType) {
	case typeDate:
		return time.DateOnly
	case typeTimestampTZ:
		return time.RFC3339Nano
	default:
		return time.DateTime + ".999999"
	}
}

// Record is one row with the names of its columns, in their order.
type Record struct {
	columns []string
	values  []any
}

// Records are the rows of r.
func (r *Rows) Records() []Record {
	records := make([]Record, len(r.Values))
	for i, row := range r.Values {
		records[i] = Record{columns: r.Columns, values: row}
	}

	return records
}

// MarshalJSON writes r as an object with a member for each column.
func (r Record) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer

	out.WriteByte('{')

	for index, column := range r.columns {
		if index > 0 {
			out.WriteByte(',')
		}

		name, err := json.Marshal(column)
		if err != nil {
			return nil, fmt.Errorf("encode the column name %q: %w", column, err)
		}

		value, err := json.Marshal(r.values[index])
		if err != nil {
			return nil, fmt.Errorf("encode the value of %s: %w", column, err)
		}

		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}

	out.WriteByte('}')

	return out.Bytes(), nil
}

// Unsigned is the value of an integer column that holds no negative one, as a
// driver returned it.
func Unsigned(value any) uint64 {
	number, _ := strconv.ParseUint(fmt.Sprint(value), 10, 64)

	return number
}
