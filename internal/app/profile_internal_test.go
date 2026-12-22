package app

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ajitpratap0/GoSQLX/pkg/sql/keywords"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

func fixedDialect(driver dbconn.Driver) dialectFunc {
	return func(string) (keywords.SQLDialect, error) { return driver.Dialect() }
}

func TestNormalizeQuery(t *testing.T) {
	t.Parallel()

	const (
		byName  = "name = ?"
		byPrice = "price = ?"
		byIDs   = "id IN (?)"
	)

	cases := []struct {
		driver    dbconn.Driver
		condition string
		want      string
	}{
		{dbconn.MySQL, "`id` = 5 and  name = 'bob'", "id = ? AND name = ?"},
		{dbconn.MySQL, "name = 'O''Brien'", byName},
		{dbconn.MySQL, `name = 'O\'Brien' and x = 'b'`, "name = ? AND x = ?"},
		{dbconn.MySQL, `name = "bob"`, byName},
		{dbconn.MySQL, "price = 1.5", byPrice},
		{dbconn.MySQL, "price = -5", byPrice},
		{dbconn.MySQL, "id in (1, 2)", byIDs},
		{dbconn.MySQL, "id in (1, 2, 3)", byIDs},
		{dbconn.PgSQL, `"name" = $1`, byName},
		{dbconn.SQLite, `"name" = 'bob'`, byName},
	}
	for _, tc := range cases {
		query := rawQuery{sql: "select id from users where " + tc.condition, ms: 0, connection: ""}

		got, err := normalizeQuery(query, fixedDialect(tc.driver))
		if want := "SELECT id FROM users WHERE " + tc.want; err != nil || got != want {
			t.Errorf("%s: %s: got %q, %v, want %q", tc.driver, tc.condition, got, err, want)
		}
	}
}

// An entry that cannot be tokenized is still grouped, by its exact text, and
// does not stop the others from being normalized.
func TestSummarizeQueriesUnnormalized(t *testing.T) {
	t.Parallel()

	broken := rawQuery{sql: "select 'unterminated", ms: 1, connection: ""}
	queries := summarizeQueries([]rawQuery{
		{"select id from users where id = 1", 1, ""},
		broken,
		{"select id from users where id = 2", 1, ""},
		broken,
	}, fixedDialect(dbconn.MySQL))

	want := []dupQ{{SQL: "SELECT id FROM users WHERE id = ?", Count: 2}, {SQL: broken.sql, Count: 2}}
	if !slices.Equal(queries.NPlusOne, want) {
		t.Errorf("n+1: got %+v, want %+v", queries.NPlusOne, want)
	}

	if queries.Unnormalized == nil || queries.Unnormalized.Count != 2 ||
		!strings.Contains(queries.Unnormalized.FirstError, broken.sql) {
		t.Errorf("unnormalized: %+v", queries.Unnormalized)
	}
}

// A double-quoted word is a string to MySQL and an identifier to Postgres, so
// each recorded connection needs its own dialect.
func TestProjectDialects(t *testing.T) {
	t.Parallel()

	dialects := projectDialects(t.Context(), laraveltest.Project(t, laraveltest.Files{
		"config/database.php": `<?php return [
			'default' => 'main',
			'connections' => [
				'main' => ['driver' => 'mariadb'],
				'reports' => ['driver' => 'pgsql'],
				'documents' => ['driver' => 'mongodb'],
			],
		];`,
	}))

	for connection, want := range map[string]keywords.SQLDialect{
		"":        keywords.DialectMySQL,
		"main":    keywords.DialectMySQL,
		"reports": keywords.DialectPostgreSQL,
	} {
		got, err := dialects(connection)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", connection, got, err, want)
		}
	}

	_, err := dialects("documents")
	if err == nil || !strings.Contains(err.Error(), "mongodb") {
		t.Errorf("documents: got %v, want an error naming mongodb", err)
	}
}

// Each profiler keeps the connection name in its own place.
func TestParsersReadConnection(t *testing.T) {
	t.Parallel()

	for name, parse := range map[string]func(dialectFunc) bool{
		sourceClockwork: func(dialects dialectFunc) bool {
			_, ok := parseClockwork([]byte(
				`{"databaseQueries":[{"query":"select 1","connection":"reports"}]}`), dialects)

			return ok
		},
		sourceDebugbar: func(dialects dialectFunc) bool {
			_, ok := parseDebugbar([]byte(`{"queries":{"statements":[
				{"sql":"select 1","connection":"db_name","explain":{"connection":"reports"}}]}}`), dialects)

			return ok
		},
	} {
		var asked []string

		parsed := parse(func(connection string) (keywords.SQLDialect, error) {
			asked = append(asked, connection)

			return keywords.DialectMySQL, nil
		})
		if !parsed || !slices.Equal(asked, []string{"reports"}) {
			t.Errorf("%s: parsed=%v, asked for connections %q, want reports", name, parsed, asked)
		}
	}
}

func TestSummarizeQueriesNPlusOne(t *testing.T) {
	t.Parallel()

	queries := summarizeQueries([]rawQuery{
		{"select id from posts", 5, ""},
		{"select id from users where id = 1", 2, ""},
		{"select id from users where id = 2", 3, ""},
		{"select id from users where id = 3", 1, ""},
	}, fixedDialect(dbconn.MySQL))
	if queries.Count != 4 {
		t.Fatalf("count %d", queries.Count)
	}

	if queries.TotalMs != 11 {
		t.Fatalf("total %v", queries.TotalMs)
	}
	// The three users-by-id queries normalize to one group ⇒ N+1 of 3.
	if len(queries.NPlusOne) != 1 || queries.NPlusOne[0].Count != 3 {
		t.Fatalf("n+1: %+v", queries.NPlusOne)
	}

	if len(queries.Slowest) == 0 || queries.Slowest[0].Ms != 5 {
		t.Fatalf("slowest: %+v", queries.Slowest)
	}
}

func TestParseClockwork(t *testing.T) {
	t.Parallel()

	req, parsed := parseClockwork([]byte(`{
		"id":"abc","method":"GET","uri":"/users","responseStatus":200,"responseDuration":42.5,
		"databaseQueries":[{"query":"select id from users","duration":3.0},{"query":"select id from users","duration":1.0}]
	}`), fixedDialect(dbconn.MySQL))
	if !parsed || req.Method != http.MethodGet || req.URI != "/users" || req.DurationMs != 42.5 {
		t.Fatalf("clockwork parse: %+v parsed=%v", req, parsed)
	}

	if req.Queries.Count != 2 || len(req.Queries.NPlusOne) != 1 {
		t.Fatalf("clockwork queries: %+v", req.Queries)
	}
}

func TestParseDebugbar(t *testing.T) {
	t.Parallel()

	// Debugbar durations are in seconds; expect ms in the output.
	req, parsed := parseDebugbar([]byte(`{
		"__meta":{"id":"x","method":"POST","uri":"/save"},
		"time":{"duration":0.25},
		"queries":{"statements":[{"sql":"insert into t values (1)","duration":0.01}]}
	}`), fixedDialect(dbconn.MySQL))
	if !parsed || req.Method != http.MethodPost || req.DurationMs != 250 {
		t.Fatalf("debugbar parse: %+v parsed=%v", req, parsed)
	}

	if req.Queries.Count != 1 || req.Queries.TotalMs != 10 {
		t.Fatalf("debugbar queries: %+v", req.Queries)
	}
}

func TestDecodeMaybe(t *testing.T) {
	t.Parallel()

	if m, ok := decodeMaybe(`{"a":1}`).(map[string]any); !ok || m["a"] != float64(1) {
		t.Fatalf("json object not decoded: %v", decodeMaybe(`{"a":1}`))
	}

	if decodeMaybe("plain text") != "plain text" {
		t.Fatal("plain string should pass through")
	}
}
