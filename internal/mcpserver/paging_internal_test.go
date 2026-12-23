package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
	"github.com/stubbedev/laraveld/internal/serve"
)

// pages calls tool with args until an answer has no next_cursor, and returns
// what rows finds in each answer.
func (c toolClient) pages(
	t *testing.T,
	tool string,
	args map[string]any,
	rows func(answer string) []string,
) [][]string {
	t.Helper()

	const tooMany = 50

	args = maps.Clone(args)

	var pages [][]string

	for range tooMany {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}

		got := c.call(t, tool, string(raw))
		if got.isError {
			t.Fatalf("%s(%s) = %s", tool, raw, got.text)
		}

		answer, after, more := strings.Cut(got.text, "next_cursor: ")
		pages = append(pages, rows(answer))

		if !more {
			return pages
		}

		args["cursor"], _, _ = strings.Cut(after, "\n")
	}

	t.Fatalf("%s(%v) still has pages after %d", tool, args, tooMany)

	return nil
}

// argLimit is the argument that sizes a page.
const argLimit = "limit"

// The arguments of state.
const (
	argKind  = "kind"
	argQueue = "queue"
)

// The pages of five rows, two on each, in order and in reverse.
const (
	rowsUp   = "01|23|4"
	rowsDown = "43|21|0"
)

// rowNumbers are the N of each rowN in answer, a digit each.
func rowNumbers(answer string) []string {
	var found []string

	for _, after := range strings.Split(answer, "row")[1:] {
		if after != "" && '0' <= after[0] && after[0] <= '9' {
			found = append(found, after[:1])
		}
	}

	return found
}

// numbers are the rows each page shows, as rowsDown.
func numbers(pages [][]string) string {
	shown := make([]string, len(pages))
	for i, page := range pages {
		shown[i] = strings.Join(page, "")
	}

	return strings.Join(shown, "|")
}

func TestDatabasePagesHoldEveryRowOnce(t *testing.T) {
	t.Parallel()

	client := newToolClient(t, databaseApp(t,
		`CREATE TABLE telescope_entries (sequence integer primary key, uuid varchar, batch_id varchar, type varchar, `+
			`content text, created_at datetime)`,
		`INSERT INTO telescope_entries (uuid, batch_id, type, content, created_at)
WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 4)
SELECT 'u', 'row' || i, 'request', '{}', '2026-03-04 05:00:00' FROM n`,
	))

	for tool, test := range map[string]struct {
		args map[string]any
		want string
	}{
		toolDBQuery: {
			args: map[string]any{"query": "SELECT batch_id FROM telescope_entries ORDER BY sequence"}, want: rowsUp,
		},
		toolTelescope: {args: map[string]any{}, want: rowsDown},
		"profile":     {args: map[string]any{}, want: rowsDown},
	} {
		test.args[argLimit] = 2

		if got := numbers(client.pages(t, tool, test.args, rowNumbers)); got != test.want {
			t.Errorf("%s pages show rows %s, want %s", tool, got, test.want)
		}
	}
}

func TestLogPagesGoBackToTheFirstEntry(t *testing.T) {
	t.Parallel()

	var app, browser strings.Builder
	for i := range 5 {
		fmt.Fprintf(&app, "[2026-03-04 05:00:0%d] local.ERROR: row%d\n#0 trace\n", i, i)
		fmt.Fprintf(&browser, "row%d\n", i)
	}

	client := newToolClient(t, laraveltest.Files{appLogFile: app.String(), browserLogFile: browser.String()})

	for source, want := range map[string]string{"app": "34|12|0", "error": "4|3|2|1|0", sourceBrowser: "34|12|0"} {
		args := map[string]any{"source": source, argLimit: 2}
		if got := numbers(client.pages(t, toolLogs, args, rowNumbers)); got != want {
			t.Errorf("source=%s pages show rows %s, want %s", source, got, want)
		}
	}
}

func TestRoutePagesHoldEveryRouteOnce(t *testing.T) {
	t.Parallel()

	names := func(answer string) []string {
		return slices.DeleteFunc([]string{",login,", ",users.show,", ",api.users.store,"}, func(name string) bool {
			return !strings.Contains(answer, name)
		})
	}
	got := routesClient(t).pages(t, toolRoutes, map[string]any{argLimit: 2}, names)

	want := [][]string{{",login,", ",users.show,"}, {",api.users.store,"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("pages = %v, want %v", got, want)
	}
}

func TestRoutePagesComeFromOneList(t *testing.T) {
	t.Parallel()

	client := routesClient(t)
	first := client.call(t, toolRoutes, `{"limit": 1}`)

	_, next, _ := strings.Cut(first.text, "next_cursor: ")
	next, _, _ = strings.Cut(next, "\n")

	err := os.WriteFile(filepath.Join(client.root, devconfig.FileName), []byte("php: [/nonexistent/php]\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	client.check(t, map[string]toolCase{
		"further page": ask(toolRoutes, `{"limit": 1, "cursor": "`+next+`"}`).shows("users.show"),
		"new list":     ask(toolRoutes, `{"limit": 1}`).shows("route:list").fails(),
	})
}

func TestProfilePagesHoldEveryRecordingOnce(t *testing.T) {
	t.Parallel()

	files := laraveltest.Files{}
	for i := range 5 {
		files[fmt.Sprintf("storage/clockwork/%d.json", i)] = fmt.Sprintf(`{"id":"row%d","method":"GET","uri":"/"}`, i)
	}

	pages := newToolClient(t, files).pages(t, "profile", map[string]any{argLimit: 2}, rowNumbers)

	shown := slices.Sorted(slices.Values(slices.Concat(pages...)))
	if got := numbers([][]string{shown}); len(pages) != 3 || got != "01234" {
		t.Errorf("%d pages show recordings %s, want 01234 on 3", len(pages), got)
	}
}

func TestLogPagesGoPastWhatOnePageReads(t *testing.T) {
	t.Parallel()

	const filler = 5 << 20

	text := "[2026-03-04 05:00:00] local.INFO: row0\n[2026-03-04 05:00:01] local.INFO: long\n" +
		strings.Repeat(strings.Repeat("x", 99)+"\n", filler/100) + "[2026-03-04 05:00:02] local.INFO: row1\n"
	client := newToolClient(t, laraveltest.Files{appLogFile: text, browserLogFile: text})

	for _, source := range []string{"app", sourceBrowser} {
		pages := client.pages(t, toolLogs, map[string]any{"source": source, "search": "row"}, rowNumbers)
		if got := numbers([][]string{slices.Concat(pages...)}); got != "10" || len(pages) < 3 {
			t.Errorf("%s log pages show rows %v, want both with empty pages between", source, pages)
		}
	}
}

// stateApp is an app with five cache keys and waiting jobs in a database and in
// redis, and with five failed jobs.
func stateApp(t *testing.T) laraveltest.Files {
	t.Helper()

	srv := resptest.Start(t)
	for i := range 5 {
		srv.Set(fmt.Sprintf("row%d", i), "")
	}

	srv.RPush("queues:a", `"row0"`, `"row1"`, `"row2"`)
	srv.RPush("queues:c", `"row3"`, `"row4"`)

	const fiveRows = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 4) `

	files := databaseApp(t,
		`CREATE TABLE cache (key varchar primary key, value text, expiration integer)`,
		`INSERT INTO cache `+fiveRows+`SELECT 'row' || i, '', 0 FROM n`,
		`CREATE TABLE jobs (id integer primary key, queue varchar, payload text, attempts integer, `+
			`reserved_at integer, available_at integer, created_at integer)`,
		`INSERT INTO jobs (queue, payload, attempts, available_at, created_at) `+
			fiveRows+`SELECT CASE WHEN i % 2 THEN 'c' ELSE 'a' END, '"row' || i || '"', 0, 0, 0 FROM n`,
		`INSERT INTO jobs (queue, payload, attempts, reserved_at, available_at, created_at) `+
			`VALUES ('a', '"row9"', 1, 1, 0, 0)`,
		`CREATE TABLE failed_jobs (id integer primary key, payload text)`,
		`INSERT INTO failed_jobs (payload) `+fiveRows+`SELECT '"row' || i || '"' FROM n`,
	)
	files["config/cache.php"] = `<?php return ['prefix' => '', 'stores' => [
    'database' => ['driver' => 'database', 'table' => 'cache'],
    'redis' => ['driver' => 'redis', 'connection' => 'default'],
]];`
	files["config/queue.php"] = `<?php return ['connections' => [
    'database' => ['driver' => 'database', 'table' => 'jobs'],
    'redis' => ['driver' => 'redis', 'connection' => 'default'],
], 'failed' => ['driver' => 'database', 'table' => 'failed_jobs']];`
	files[laravel.DotEnv] = "REDIS_HOST=" + serve.DefaultHost + "\nREDIS_PORT=" + srv.Port() + "\nREDIS_PREFIX=\n"

	return files
}

func TestStatePagesHoldEveryKeyAndJobOnce(t *testing.T) {
	t.Parallel()

	client := newToolClient(t, stateApp(t))
	waiting := func(answer string) []string {
		_, after, _ := strings.Cut(answer, "\nsample")

		return rowNumbers(after)
	}

	for name, test := range map[string]struct {
		args map[string]any
		rows func(answer string) []string
		want string
	}{
		"database cache": {
			args: map[string]any{argKind: "cache", "store": "database"}, rows: rowNumbers, want: rowsUp,
		},
		"database queue": {
			args: map[string]any{argKind: argQueue, "connection": "database", argQueue: "c,b,a"},
			rows: waiting, want: "02|41|3",
		},
		"redis queue": {
			args: map[string]any{argKind: argQueue, "connection": "redis", argQueue: "a,b,c"},
			rows: waiting, want: rowsUp,
		},
		"failed jobs": {args: map[string]any{argKind: "failed"}, rows: rowNumbers, want: rowsDown},
	} {
		test.args[argLimit] = 2

		if got := numbers(client.pages(t, "state", test.args, test.rows)); got != test.want {
			t.Errorf("%s: pages show rows %s, want %s", name, got, test.want)
		}
	}

	keys := client.pages(t, "state", map[string]any{argKind: "cache", "store": "redis", argLimit: 2}, rowNumbers)
	if got := numbers([][]string{slices.Sorted(slices.Values(slices.Concat(keys...)))}); got != "01234" {
		t.Errorf("redis cache: pages show rows %v, want each of 01234 once", keys)
	}
}

func TestDocsPagesHoldEveryLineOnce(t *testing.T) {
	t.Parallel()

	const lines = 6000

	var text strings.Builder
	for i := range lines {
		fmt.Fprintf(&text, "line %d %s\n", i, strings.Repeat("x", 90))
	}

	docs := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, text.String())
	}))
	t.Cleanup(docs.Close)

	client := newToolClientIn(t, laraveltest.Files{}, map[string]string{"LARAVELD_DOCS_URL": docs.URL})
	pages := client.pages(t, "docs_search", map[string]any{"query": "jobs"}, func(answer string) []string {
		return strings.FieldsFunc(answer, func(r rune) bool { return r == '\n' })
	})

	if got := strings.Join(slices.Concat(pages...), "\n") + "\n"; len(pages) < 2 || got != text.String() {
		t.Errorf("%d pages hold %d bytes, want the %d bytes the docs answered with", len(pages), len(got), text.Len())
	}
}
