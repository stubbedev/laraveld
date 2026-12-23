package dbconn

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stubbedev/storm/orm"
)

func eventsDB(t *testing.T) *sql.DB {
	t.Helper()

	sqlDB, err := sql.Open(string(SQLite), ":memory:")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)

	for _, stmt := range []string{
		`CREATE TABLE events (at datetime, day date, body blob)`,
		`INSERT INTO events VALUES ('2026-03-04 05:06:07', '2026-03-04', x'6869'), (NULL, NULL, NULL)`,
	} {
		_, err = sqlDB.ExecContext(t.Context(), stmt)
		if err != nil {
			t.Fatal(err)
		}
	}

	return sqlDB
}

func TestQueryWritesTimesAsTheColumnStoresThem(t *testing.T) {
	t.Parallel()

	rows, err := SQLite.Select(t.Context(), eventsDB(t),
		orm.From("events").Select("at", "day", "body").OrderByDesc("at"))
	if err != nil {
		t.Fatal(err)
	}

	want := `[{"at":"2026-03-04 05:06:07","day":"2026-03-04","body":"hi"},{"at":null,"day":null,"body":null}]`

	got, err := json.Marshal(rows.Records())
	if err != nil || string(got) != want || rows.More {
		t.Errorf("rows = %s, more %v, %v; want %s", got, rows.More, err, want)
	}
}

func TestQueryWindowReadsOnlyItsRows(t *testing.T) {
	t.Parallel()

	for window, want := range map[Window]struct {
		rows int
		more bool
	}{
		{Skip: 0, Limit: 1}: {rows: 1, more: true},
		{Skip: 0, Limit: 2}: {rows: 2, more: false},
		{Skip: 1, Limit: 2}: {rows: 1, more: false},
		{Skip: 5, Limit: 2}: {rows: 0, more: false},
	} {
		rows, err := QueryWindow(t.Context(), eventsDB(t), window, "SELECT at FROM events ORDER BY at DESC")
		if err != nil || len(rows.Values) != want.rows || rows.More != want.more {
			t.Errorf("%+v = %+v, %v; want %+v", window, rows, err, want)
		}
	}
}
