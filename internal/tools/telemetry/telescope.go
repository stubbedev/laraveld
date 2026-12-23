package telemetry

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	telescopeDefaultLimit = 50
	// telescopeSlowQueryMs mirrors Telescope's default slow-query threshold.
	telescopeSlowQueryMs       = 100
	telescopePruneDefaultHours = 24
)

var errTelescopeUnavailable = errors.New("telescope_entries table not found")

// entryKind is a kind of Telescope entry, as the tool names it.
type entryKind string

const (
	kindRequests entryKind = "requests"
	kindQueries  entryKind = "queries"
)

// entryTypes are the kinds and the value of Telescope's type column for each.
func entryTypes() []struct {
	kind   entryKind
	column string
} {
	return []struct {
		kind   entryKind
		column string
	}{
		{kindRequests, "request"},
		{kindQueries, "query"},
		{"exceptions", "exception"},
		{"logs", "log"},
		{"http_client", "client_request"},
		{"mail", "mail"},
		{"notifications", "notification"},
		{"jobs", "job"},
		{"events", "event"},
		{"models", "model"},
		{"cache", "cache"},
		{"redis", "redis"},
		{"schedule", "schedule"},
		{"views", "view"},
		{"dumps", "dump"},
		{"commands", "command"},
		{"gates", "gate"},
		{"batches", "batch"},
	}
}

// Values are the kinds of entries.
func (entryKind) Values() []string {
	types := entryTypes()

	kinds := make([]string, len(types))
	for i, entry := range types {
		kinds[i] = string(entry.kind)
	}

	return kinds
}

// column is the value of Telescope's type column for k.
func (k entryKind) column() string {
	for _, entry := range entryTypes() {
		if entry.kind == k {
			return entry.column
		}
	}

	return ""
}

type telescopeEntry struct {
	UUID      string `json:"uuid"`
	BatchID   string `json:"batch_id,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	Content   any    `json:"content"`
}

// storageArgs is the argument of a tool that reads Telescope's database.
type storageArgs struct {
	Connection string `json:"connection,omitzero" jsonschema:"Connection holding telescope_entries."`
}

//nolint:lll // struct tags cannot be wrapped
type telescopeArgs struct {
	workspace.AppArgs
	mcptool.Rendering
	storageArgs

	Type       entryKind `json:"type"                 jsonschema:"Entry type to query."`
	ID         string    `json:"id,omitzero"          jsonschema:"Fetch one entry's full content by uuid."`
	Limit      int       `json:"limit,omitzero"       jsonschema:"Most entries to return."                   maximum:"100"  minimum:"1"`
	Slow       bool      `json:"slow,omitzero"        jsonschema:"queries: only slow ones."`
	SinceHours int       `json:"since_hours,omitzero" jsonschema:"Only entries of the last N hours."         maximum:"8760" minimum:"1"`
	Tag        string    `json:"tag,omitzero"         jsonschema:"Only entries carrying this Telescope tag."`
	RequestID  string    `json:"request_id,omitzero"  jsonschema:"Only entries of this request batch."`
}

func (r *reader) telescope(ctx context.Context, proj *laravel.Project, args telescopeArgs) (mcptool.Result, error) {
	dbConn, err := openTelescope(ctx, proj, args.Connection)
	if errors.Is(err, errTelescopeUnavailable) {
		return telescopeUnavailable(proj), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	defer func() { _ = dbConn.Close() }()

	if args.ID != "" {
		return telescopeEntryByID(ctx, dbConn, args.ID)
	}

	query, qargs := buildTelescopeQuery(args, appTime(proj, r.apps.Now()))

	res, err := dbconn.Query(ctx, dbConn, dbConn.Driver.Rebind(query), qargs...)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("list the Telescope entries: %w", err)
	}

	entries := filterTelescopeEntries(res.Values, telescopeEntryFilter(args))
	if len(entries) == 0 {
		return mcptool.Text(fmt.Sprintf("No Telescope %s entries found.", args.Type)), nil
	}

	return mcptool.Data(entries), nil
}

func telescopeEntryByID(ctx context.Context, dbConn *dbconn.DB, entryID string) (mcptool.Result, error) {
	res, err := dbconn.Query(ctx,
		dbConn,
		dbConn.Driver.Rebind("SELECT uuid, batch_id, content, created_at FROM telescope_entries WHERE uuid = ?"),
		entryID,
	)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("read the Telescope entry %s: %w", entryID, err)
	}

	if len(res.Values) == 0 {
		return mcptool.Text("No Telescope entry with uuid " + entryID), nil
	}

	return mcptool.Data(rowToEntry(res.Values[0])), nil
}

// telescopeEntryFilter picks which listed entries to keep: only slow ones for
// queries with slow=true, else all.
func telescopeEntryFilter(args telescopeArgs) func(telescopeEntry) bool {
	if args.Type == kindQueries && args.Slow {
		return func(entry telescopeEntry) bool { return isSlowQuery(entry.Content) }
	}

	return func(telescopeEntry) bool { return true }
}

// filterTelescopeEntries decodes rows into entries, keeping those keep accepts.
func filterTelescopeEntries(rows [][]any, keep func(telescopeEntry) bool) []telescopeEntry {
	entries := make([]telescopeEntry, 0, len(rows))
	for _, row := range rows {
		entry := rowToEntry(row)
		if !keep(entry) {
			continue
		}

		entries = append(entries, entry)
	}

	return entries
}

// telescopeTimeLayout is how created_at is compared: Laravel's datetime format.
const telescopeTimeLayout = time.DateTime

// appTime is now in the app's configured timezone (app.timezone), which is
// the zone Laravel stamps created_at columns in.
func appTime(p *laravel.Project, now time.Time) time.Time {
	loc, err := time.LoadLocation(p.ConfigStringOr("app.timezone", "UTC"))
	if err != nil {
		return now.UTC()
	}

	return now.In(loc)
}

// buildTelescopeQuery assembles the list query + args for the entries args
// selects. now anchors
// since_hours, in the zone created_at is stored in.
func buildTelescopeQuery(args telescopeArgs, now time.Time) (string, []any) {
	query := "SELECT uuid, batch_id, content, created_at FROM telescope_entries WHERE type = ?"
	qargs := []any{args.Type.column()}

	if args.RequestID != "" {
		query += " AND batch_id = ?"

		qargs = append(qargs, args.RequestID)
	}

	if args.SinceHours > 0 {
		cutoff := now.Add(-time.Duration(args.SinceHours) * time.Hour).Format(telescopeTimeLayout)
		query += " AND created_at >= ?"

		qargs = append(qargs, cutoff)
	}

	if args.Tag != "" {
		query += " AND uuid IN (SELECT entry_uuid FROM telescope_entries_tags WHERE tag = ?)"

		qargs = append(qargs, args.Tag)
	}

	query += " ORDER BY sequence DESC LIMIT ?"

	return query, append(qargs, args.Limit)
}

// openTelescope opens the database Telescope writes to, as the connection
// argument or config/telescope.php name it. It returns an error wrapping
// errTelescopeUnavailable when that database has no telescope_entries table.
func openTelescope(ctx context.Context, proj *laravel.Project, connection string) (*dbconn.DB, error) {
	dbConn, err := dbconn.OpenPinged(ctx, proj, telescopeConn(proj, connection))
	if err != nil {
		return nil, fmt.Errorf("open the telescope database: %w", err)
	}

	var one int

	err = dbConn.QueryRowContext(ctx, "SELECT 1 FROM telescope_entries LIMIT 1").Scan(&one)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, errors.Join(fmt.Errorf("%w: %w", errTelescopeUnavailable, err), dbConn.Close())
	}

	return dbConn, nil
}

func telescopeUnavailable(p *laravel.Project) mcptool.Result {
	msg := "Telescope is not available: the telescope_entries table was not found. "
	if p.HasPackage(laravel.TelescopePackage) {
		msg += laravel.TelescopePackage + " is installed — run `php artisan migrate` and ensure TELESCOPE_ENABLED is on " +
			"and the storage driver is 'database'."
	} else {
		msg += laravel.TelescopePackage + " is not installed. Install it (composer require " +
			laravel.TelescopePackage + ") to use this tool. The other tools (db_query, logs, etc.) work without it."
	}

	return mcptool.Text(msg)
}

func rowToEntry(row []any) telescopeEntry {
	batchID := ""
	if row[1] != nil {
		batchID = fmt.Sprint(row[1])
	}

	return telescopeEntry{
		UUID:      fmt.Sprint(row[0]),
		BatchID:   batchID,
		CreatedAt: fmt.Sprint(row[3]),
		Content:   decodeTelescopeContent(fmt.Sprint(row[2])),
	}
}

// decodeTelescopeContent returns the entry's JSON content decoded, or the raw
// string when it isn't valid JSON (nil when empty).
func decodeTelescopeContent(raw string) any {
	if raw == "" {
		return nil
	}

	var decoded any
	if json.Unmarshal([]byte(raw), &decoded) == nil {
		return decoded
	}

	return raw
}

// isSlowQuery reports whether a decoded query entry content is slow (>100ms),
// using Telescope's own `slow` flag when present, else the `time` field.
func isSlowQuery(content any) bool {
	entry, ok := content.(map[string]any)
	if !ok {
		return false
	}

	if slow, ok := entry["slow"].(bool); ok && slow {
		return true
	}

	return loosejson.Float(entry["time"]) > telescopeSlowQueryMs
}

// telescopeConn resolves which DB connection holds Telescope's entries: the
// explicit arg, else config/telescope.php's storage connection (null = default).
func telescopeConn(p *laravel.Project, connection string) string {
	configured, _ := p.LookupConfigString("telescope.storage.database.connection")

	return cmp.Or(connection, configured)
}

type pruneArgs struct {
	workspace.AppArgs
	storageArgs

	Hours int `json:"hours,omitzero" jsonschema:"Delete entries older than this many hours." minimum:"1"`
}

func (r *reader) prune(ctx context.Context, proj *laravel.Project, args pruneArgs) (mcptool.Result, error) {
	dbConn, err := openTelescope(ctx, proj, args.Connection)
	if errors.Is(err, errTelescopeUnavailable) {
		return telescopeUnavailable(proj), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	defer func() { _ = dbConn.Close() }()

	cutoff := appTime(proj, r.apps.Now()).Add(-time.Duration(args.Hours) * time.Hour).Format(telescopeTimeLayout)
	// telescope_entries_tags has an ON DELETE CASCADE FK on entry_uuid, so
	// deleting the entries clears their tags too.
	res, err := dbConn.ExecContext(
		ctx,
		dbConn.Driver.Rebind("DELETE FROM telescope_entries WHERE created_at < ?"),
		cutoff,
	)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("pruning telescope entries: %w", err)
	}

	pruned, _ := res.RowsAffected()

	return mcptool.Text(fmt.Sprintf("Pruned %d Telescope entries older than %d hours.", pruned, args.Hours)), nil
}
