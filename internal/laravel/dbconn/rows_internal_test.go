package dbconn

import (
	"database/sql"
	"encoding/json"
	"testing"
)

const eventsQuery = `SELECT at, day, body FROM events ORDER BY at DESC`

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

	rows, err := Query(t.Context(), eventsDB(t), eventsQuery)
	if err != nil {
		t.Fatal(err)
	}

	want := `[{"at":"2026-03-04 05:06:07","day":"2026-03-04","body":"hi"},{"at":null,"day":null,"body":null}]`

	got, err := json.Marshal(rows.Records())
	if err != nil || string(got) != want || rows.More {
		t.Errorf("rows = %s, more %v, %v; want %s", got, rows.More, err, want)
	}
}

func TestQueryFirstStopsAtItsLimit(t *testing.T) {
	t.Parallel()

	for limit, more := range map[int]bool{1: true, 2: false} {
		rows, err := QueryFirst(t.Context(), eventsDB(t), limit, eventsQuery)
		if err != nil || len(rows.Values) != limit || rows.More != more {
			t.Errorf("first %d = %+v, %v; want more %v", limit, rows, err, more)
		}
	}
}
