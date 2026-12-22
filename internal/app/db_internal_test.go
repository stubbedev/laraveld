package app

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

// slowQueryTimeKey is the query entry field isSlowQuery reads the duration from.
const slowQueryTimeKey = "time"

func TestIsSlowQuery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		content any
		want    bool
	}{
		{map[string]any{"slow": true}, true},
		{map[string]any{slowQueryTimeKey: float64(150)}, true},
		{map[string]any{slowQueryTimeKey: float64(50)}, false},
		{map[string]any{slowQueryTimeKey: "120.5"}, true},
		{map[string]any{slowQueryTimeKey: "10"}, false},
		{map[string]any{}, false},
		{"not a map", false},
	}
	for i, c := range cases {
		if got := isSlowQuery(c.content); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
}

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

	_, err = queryReadOnly(ctx, readOnlyDB, "INSERT INTO t VALUES (1) RETURNING id")
	if err == nil {
		t.Error("write through queryReadOnly succeeded, want an error")
	}

	res, err := queryReadOnly(ctx, readOnlyDB, "SELECT count(*) FROM t")
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if got := res.Rows[0][0]; got != int64(0) {
		t.Errorf("row count = %v, want 0", got)
	}

	_, err = sqlDB.ExecContext(ctx, "INSERT INTO t VALUES (2)")
	if err != nil {
		t.Errorf("connection left read-only after queryReadOnly: %v", err)
	}
}
