package database

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// queryReadOnly must stop a write even if one got past checkReadOnlyQuery, and
// must hand the pooled SQLite connection back writable.
func TestQueryReadOnlySQLite(t *testing.T) {
	t.Parallel()

	sqlDB, err := sql.Open(string(dbconn.SQLite), filepath.Join(t.TempDir(), "ro.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()

	sqlDB.SetMaxOpenConns(1) // force the same connection to be reused

	ctx := t.Context()
	readOnlyDB := &dbconn.DB{DB: sqlDB, Driver: dbconn.SQLite, Schema: "", Prefix: ""}

	_, err = sqlDB.ExecContext(ctx, "CREATE TABLE t (id INTEGER)")
	if err != nil {
		t.Fatal(err)
	}

	_, err = queryReadOnly(ctx, readOnlyDB, "INSERT INTO t VALUES (1) RETURNING id", dbconn.Window{Skip: 0, Limit: 10})
	if err == nil {
		t.Error("write through queryReadOnly succeeded, want an error")
	}

	res, err := queryReadOnly(ctx, readOnlyDB, "SELECT count(*) FROM t", dbconn.Window{Skip: 0, Limit: 10})
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if got := res.Values[0][0]; got != int64(0) {
		t.Errorf("row count = %v, want 0", got)
	}

	_, err = sqlDB.ExecContext(ctx, "INSERT INTO t VALUES (2)")
	if err != nil {
		t.Errorf("connection left read-only after queryReadOnly: %v", err)
	}
}
