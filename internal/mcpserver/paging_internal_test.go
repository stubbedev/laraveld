package mcpserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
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

// numbers are the rows each page shows, as "43|21|0".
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
			args: map[string]any{"query": "SELECT batch_id FROM telescope_entries ORDER BY sequence"}, want: "01|23|4",
		},
		toolTelescope: {args: map[string]any{}, want: "43|21|0"},
		"profile":     {args: map[string]any{}, want: "43|21|0"},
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
