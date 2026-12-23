// Package dbconntest builds SQLite databases for tests.
package dbconntest

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// SQLite is the path of a new database that stmts ran on, and a handle on it.
func SQLite(t *testing.T, stmts ...string) (string, *sql.DB) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "database.sqlite")

	sqlDB, err := sql.Open(string(dbconn.SQLite), path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sqlDB.Close() })

	for _, stmt := range stmts {
		_, err = sqlDB.ExecContext(t.Context(), stmt)
		if err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	return path, sqlDB
}
