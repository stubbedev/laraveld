package telescope_test

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn/dbconntest"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/telescope"
)

const (
	requests      = "request"
	queries       = "query"
	slow          = "slow"
	secondRequest = "r-3"
	slowQuery     = "q-2"
	firstBatch    = "b-1"
	secondBatch   = "b-2"
	firstRequest  = "r-1"
	bothTagged    = "q-4"
	admin         = "Auth:1"
	first         = "2026-01-01 10:00:00"
	second        = "2026-01-01 11:00:00"
	third         = "2026-01-01 12:00:00"
)

func openStore(t *testing.T, prefix string, stmts ...string) (*telescope.Store, *sql.DB, error) {
	t.Helper()

	path, handle := dbconntest.SQLite(t, stmts...)
	proj := laraveltest.Project(t, laraveltest.Files{
		"config/database.php": `<?php return ['default' => 'sqlite', 'connections' => ['sqlite' => [` +
			`'driver' => 'sqlite', 'prefix' => '` + prefix + `', 'database' => '` + path + `']]];`,
	})

	store, err := telescope.Open(t.Context(), proj, "")
	if err == nil {
		t.Cleanup(func() { _ = store.Close() })
	}

	return store, handle, err //nolint:wrapcheck // the test asserts what Open returns
}

// recorded is a store, on a connection with a table prefix, of four entries, r-1 to q-4, whose UUIDs end in their
// sequence.
func recorded(t *testing.T, prefix string) (*telescope.Store, *sql.DB) {
	t.Helper()

	store, handle, err := openStore(
		t,
		prefix,
		`CREATE TABLE `+prefix+`telescope_entries (sequence integer primary key, uuid varchar unique, batch_id varchar, `+
			`type varchar, content text, created_at datetime)`,
		`CREATE INDEX `+prefix+`telescope_entries_batch_id_index ON `+prefix+`telescope_entries (batch_id)`,
		`CREATE INDEX `+prefix+`telescope_entries_created_at_index ON `+prefix+`telescope_entries (created_at)`,
		`CREATE TABLE `+prefix+`telescope_entries_tags (entry_uuid varchar, tag varchar, primary key (entry_uuid, tag))`,
		`INSERT INTO `+prefix+`telescope_entries (uuid, batch_id, type, content, created_at) VALUES
			('r-1', 'b-1', 'request', '{"uri":"/a"}', '`+first+`'),
			('q-2', 'b-1', 'query', '{"sql":"select 1"}', '`+first+`'),
			('r-3', 'b-2', 'request', '{"uri":"/b"}', '`+second+`'),
			('q-4', 'b-2', 'query', '{"sql":"select 2"}', '`+third+`')`,
		`INSERT INTO `+prefix+`telescope_entries_tags (entry_uuid, tag) VALUES
			('q-2', 'slow'), ('q-4', 'slow'), ('q-4', 'Auth:1'), ('r-3', 'Auth:1')`,
	)
	if err != nil {
		t.Fatal(err)
	}

	return store, handle
}

func uuids(entries []telescope.Entry) []string {
	found := make([]string, len(entries))
	for i, entry := range entries {
		found[i] = entry.UUID
	}

	return found
}

func TestNewestSelectsEntries(t *testing.T) {
	t.Parallel()

	store, _ := recorded(t, "")
	everything := telescope.Filter{Before: 0, Type: "", Batch: "", Since: "", Tags: nil}

	for name, test := range map[string]struct {
		narrow func(*telescope.Filter)
		limit  int
		want   []string
	}{
		"all":         {func(*telescope.Filter) {}, 10, []string{bothTagged, secondRequest, slowQuery, firstRequest}},
		"limit":       {func(*telescope.Filter) {}, 2, []string{bothTagged, secondRequest}},
		"before":      {func(f *telescope.Filter) { f.Before = 3 }, 10, []string{slowQuery, firstRequest}},
		"type":        {func(f *telescope.Filter) { f.Type = requests }, 10, []string{secondRequest, firstRequest}},
		"batch":       {func(f *telescope.Filter) { f.Batch = firstBatch }, 10, []string{slowQuery, firstRequest}},
		"since":       {func(f *telescope.Filter) { f.Since = second }, 10, []string{bothTagged, secondRequest}},
		"tag":         {func(f *telescope.Filter) { f.Tags = []string{slow} }, 10, []string{bothTagged, slowQuery}},
		"every tag":   {func(f *telescope.Filter) { f.Tags = []string{slow, admin} }, 10, []string{bothTagged}},
		"no such tag": {func(f *telescope.Filter) { f.Tags = []string{"none"} }, 10, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			filter := everything
			test.narrow(&filter)

			entries, err := store.Newest(t.Context(), filter, test.limit)
			if err != nil {
				t.Fatal(err)
			}

			if got := uuids(entries); !slices.Equal(got, test.want) {
				t.Errorf("entries = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFindReadsAnEntry(t *testing.T) {
	t.Parallel()

	store, _ := recorded(t, "")

	entry, found, err := store.Find(t.Context(), secondRequest)
	if err != nil || !found {
		t.Fatalf("find r-3: found %t, %v", found, err)
	}

	if entry.Sequence != 3 || entry.BatchID != secondBatch || entry.CreatedAt != second ||
		entry.Content != `{"uri":"/b"}` {
		t.Errorf("entry = %+v", entry)
	}

	_, found, err = store.Find(t.Context(), "gone")
	if err != nil || found {
		t.Errorf("find an unknown uuid: found %t, %v", found, err)
	}
}

func TestInBatchesReadsOneKind(t *testing.T) {
	t.Parallel()

	store, _ := recorded(t, "")

	entries, err := store.InBatches(t.Context(), queries, []string{firstBatch, secondBatch})
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, entry := range entries {
		got[entry.BatchID] = entry.Content
	}

	if len(entries) != 2 || got[firstBatch] != `{"sql":"select 1"}` || got[secondBatch] != `{"sql":"select 2"}` {
		t.Errorf("query entries by batch = %q", got)
	}
}

func TestPruneDeletesWhatIsOlder(t *testing.T) {
	t.Parallel()

	// More than one statement deletes.
	const more = 1500

	store, handle := recorded(t, "")

	_, err := handle.ExecContext(t.Context(),
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO telescope_entries (uuid, batch_id, type, content, created_at)
		SELECT 'old-' || i, 'b-0', 'query', '{}', '`+first+`' FROM n`, more)
	if err != nil {
		t.Fatal(err)
	}

	pruned, err := store.Prune(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}

	if pruned != more+2 {
		t.Errorf("pruned %d entries, want %d", pruned, more+2)
	}

	left, err := store.Newest(t.Context(), telescope.Filter{Before: 0, Type: "", Batch: "", Since: "", Tags: nil}, more)
	if err != nil {
		t.Fatal(err)
	}

	if got := uuids(left); !slices.Equal(got, []string{bothTagged, secondRequest}) {
		t.Errorf("left %q, want the entries from the cutoff on", got)
	}
}

func TestStoreUsesTheTablePrefix(t *testing.T) {
	t.Parallel()

	store, _ := recorded(t, "app_")

	slowOnes, err := store.Newest(t.Context(),
		telescope.Filter{Before: 4, Type: queries, Batch: firstBatch, Since: first, Tags: []string{slow}}, 10)
	if err != nil {
		t.Fatal(err)
	}

	if got := uuids(slowOnes); !slices.Equal(got, []string{slowQuery}) {
		t.Errorf("slow queries = %q, want %q", got, slowQuery)
	}

	_, found, err := store.Find(t.Context(), secondRequest)
	if err != nil || !found {
		t.Errorf("find %s: found %t, %v", secondRequest, found, err)
	}

	inBatch, err := store.InBatches(t.Context(), queries, []string{secondBatch})
	if err != nil || len(inBatch) != 1 {
		t.Errorf("queries of a batch = %+v, %v, want one", inBatch, err)
	}

	pruned, err := store.Prune(t.Context(), second)
	if err != nil || pruned != 2 {
		t.Errorf("pruned %d entries, %v, want 2", pruned, err)
	}
}

func TestOpenTellsThatTelescopeIsMissing(t *testing.T) {
	t.Parallel()

	_, _, err := openStore(t, "", `CREATE TABLE users (id integer primary key)`)
	if !errors.Is(err, telescope.ErrUnavailable) {
		t.Errorf("open without Telescope's tables = %v, want ErrUnavailable", err)
	}
}
