package dbconn

import (
	"context"
	"database/sql"
	"fmt"
)

// Rows is the result of any query: its columns and the value of each in every
// row.
type Rows struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Count   int      `json:"count"`
}

// Queryer is what Query reads through: a *sql.DB, *sql.Conn or *sql.Tx.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Query runs an arbitrary SQL query and returns a generic column/row result,
// with NULLs as nil and []byte stringified.
func Query(ctx context.Context, db Queryer, query string, args ...any) (*Rows, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("run query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("read result columns: %w", err)
	}

	res := &Rows{Columns: cols, Rows: nil, Count: 0}
	for rows.Next() {
		row, scanErr := scanRow(rows, len(cols))
		if scanErr != nil {
			return nil, scanErr
		}

		res.Rows = append(res.Rows, row)
	}

	res.Count = len(res.Rows)

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read result rows: %w", err)
	}

	return res, nil
}

// scanRow reads the current row generically, stringifying []byte values.
func scanRow(rows *sql.Rows, width int) ([]any, error) {
	raw := make([]any, width)

	ptrs := make([]any, width)
	for i := range raw {
		ptrs[i] = &raw[i]
	}

	err := rows.Scan(ptrs...)
	if err != nil {
		return nil, fmt.Errorf("scan result row: %w", err)
	}

	for i, v := range raw {
		if b, ok := v.([]byte); ok {
			raw[i] = string(b)
		}
	}

	return raw, nil
}
