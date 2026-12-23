package database

import (
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn/dbconntest"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

// queryReadOnly must stop a write even if one got past checkReadOnlyQuery.
func TestQueryReadOnlySQLite(t *testing.T) {
	t.Parallel()

	path, _ := dbconntest.SQLite(t, "CREATE TABLE t (id INTEGER)")
	proj := laraveltest.Project(t, laraveltest.Files{
		"config/database.php": `<?php return ['default' => 'sqlite', 'connections' => ['sqlite' => [` +
			`'driver' => 'sqlite', 'database' => '` + path + `']]];`,
	})

	sqlDB, err := dbconn.OpenReadOnly(t.Context(), proj, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()

	window := dbconn.Window{Skip: 0, Limit: 10}

	_, err = queryReadOnly(t.Context(), sqlDB, "INSERT INTO t VALUES (1) RETURNING id", window)
	if err == nil {
		t.Error("write through queryReadOnly succeeded, want an error")
	}

	res, err := queryReadOnly(t.Context(), sqlDB, "SELECT count(*) FROM t", window)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if got := res.Values[0][0]; got != int64(0) {
		t.Errorf("row count = %v, want 0", got)
	}
}
