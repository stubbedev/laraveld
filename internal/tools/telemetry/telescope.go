package telemetry

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	telescopeDefaultLimit      = 50
	telescopePruneDefaultHours = 24
	// telescopeSlowTag is the tag Telescope gives a query slower than the
	// app's threshold.
	telescopeSlowTag = "slow"
)

var errTelescopeUnavailable = errors.New("telescope_entries table not found")

// entryKind is a kind of Telescope entry, as the tool names it.
type entryKind string

const (
	kindRequests entryKind = "requests"
	kindQueries  entryKind = "queries"
)

// entryType is a kind of entry and the value of Telescope's type column for it.
type entryType struct {
	kind   entryKind
	column string
}

func entryTypes() []entryType {
	return []entryType{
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
	RequestID string `json:"request_id"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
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
	mcptool.Paging
	storageArgs

	Type       entryKind `json:"type,omitzero"        jsonschema:"Entry type to list. Default: every type."`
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

	before, err := mcptool.Resume(args.Paging, newestSequence)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the list: %w", err)
	}

	query, qargs := buildTelescopeQuery(args, before, appTime(proj, r.apps.Now()))

	res, err := dbconn.Query(ctx, dbConn, dbConn.Driver.Rebind(query), qargs...)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("list the Telescope entries: %w", err)
	}

	if len(res.Values) == 0 {
		return mcptool.Text("No matching Telescope entries found."), nil
	}

	entries := make([]telescopeEntry, len(res.Values))
	for i, row := range res.Values {
		entries[i] = rowToEntry(row)
		entries[i].Content = outline(entries[i].Content)
	}

	shown := entries[:min(len(entries), args.Limit)]

	return mcptool.Paged(args.Paging, mcptool.Page[telescopeEntry]{
		Rows: shown, More: len(shown) < len(entries),
		After: func(count int) any { return sequenceOf(res.Values[count-1][sequenceColumn]) },
		Answer: func(rows []telescopeEntry) mcptool.Result {
			return mcptool.Data(rows).WithNote("Nested and long content is shortened; pass `id` for an entry's all.")
		},
	}), nil
}

// newestSequence is the position of a list that starts at the newest entry.
const newestSequence int64 = 0

// sequenceOf is the value of a sequence column as the driver returned it.
func sequenceOf(value any) int64 {
	sequence, _ := strconv.ParseInt(fmt.Sprint(value), 10, 64)

	return sequence
}

// maxOutlined is how much of a text an outline keeps.
const maxOutlined = 500

// outline is content as a list shows it: long texts cut, and of an object or
// list in it only how much it holds.
func outline(content any) any {
	fields, isObject := content.(map[string]any)
	if !isObject {
		return outlineValue(content)
	}

	out := make(map[string]any, len(fields))
	for name, value := range fields {
		out[name] = outlineValue(value)
	}

	return out
}

func outlineValue(value any) any {
	switch typed := value.(type) {
	case string:
		if len(typed) <= maxOutlined {
			return typed
		}

		return strings.ToValidUTF8(typed[:maxOutlined], "") + "…"
	case map[string]any:
		return fmt.Sprintf("{%d fields}", len(typed))
	case []any:
		return fmt.Sprintf("[%d items]", len(typed))
	default:
		return value
	}
}

// sequenceColumn is the place of sequence in telescopeColumns.
const sequenceColumn = 5

// telescopeColumns are the columns rowToEntry reads, in its order.
const telescopeColumns = "uuid, batch_id, type, content, created_at, sequence"

func telescopeEntryByID(ctx context.Context, dbConn *dbconn.DB, entryID string) (mcptool.Result, error) {
	res, err := dbconn.Query(
		ctx, dbConn, dbConn.Driver.Rebind("SELECT "+telescopeColumns+" FROM telescope_entries WHERE uuid = ?"), entryID,
	)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("read the Telescope entry %s: %w", entryID, err)
	}

	if len(res.Values) == 0 {
		return mcptool.Text("No Telescope entry with uuid " + entryID), nil
	}

	return mcptool.Data(rowToEntry(res.Values[0])), nil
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
// selects, one more than its limit to tell whether any follow. Entries come from
// sequence before down; now anchors since_hours, in the zone created_at is
// stored in.
func buildTelescopeQuery(args telescopeArgs, before int64, now time.Time) (string, []any) {
	var (
		conditions []string
		qargs      []any
	)

	where := func(condition string, value any) {
		conditions = append(conditions, condition)
		qargs = append(qargs, value)
	}

	const tagged = "uuid IN (SELECT entry_uuid FROM telescope_entries_tags WHERE tag = ?)"

	if before != newestSequence {
		where("sequence < ?", before)
	}

	if args.Type != "" {
		where("type = ?", args.Type.column())
	}

	if args.RequestID != "" {
		where("batch_id = ?", args.RequestID)
	}

	if args.SinceHours > 0 {
		where("created_at >= ?", now.Add(-time.Duration(args.SinceHours)*time.Hour).Format(telescopeTimeLayout))
	}

	if args.Tag != "" {
		where(tagged, args.Tag)
	}

	if args.Slow {
		where(tagged, telescopeSlowTag)
	}

	query := "SELECT " + telescopeColumns + " FROM telescope_entries"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	return query + " ORDER BY sequence DESC LIMIT ?", append(qargs, args.Limit+1)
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

// rowToEntry reads a row of telescopeColumns.
func rowToEntry(row []any) telescopeEntry {
	return telescopeEntry{
		UUID:      fmt.Sprint(row[0]),
		RequestID: fmt.Sprint(row[1]),
		Type:      fmt.Sprint(row[2]),
		CreatedAt: fmt.Sprint(row[4]),
		Content:   decodeTelescopeContent(fmt.Sprint(row[3])),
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

	pruned, err := pruneEntries(ctx, dbConn, cutoff)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("prune the Telescope entries, %d are deleted: %w", pruned, err)
	}

	return mcptool.Text(fmt.Sprintf("Pruned %d Telescope entries older than %d hours.", pruned, args.Hours)), nil
}

// pruneBatch is how many entries one statement deletes, which bounds how long
// it holds its locks while the app records.
const pruneBatch = 1000

// pruneEntries deletes the entries created before cutoff and returns how many
// it deleted. Their tags go with them, by the foreign key.
func pruneEntries(ctx context.Context, dbConn *dbconn.DB, cutoff string) (int, error) {
	oldest := dbConn.Driver.Rebind(
		"SELECT sequence FROM telescope_entries WHERE created_at < ? ORDER BY created_at, sequence LIMIT ?",
	)

	for pruned := 0; ; {
		rows, err := dbconn.Query(ctx, dbConn, oldest, cutoff, pruneBatch)
		if err != nil {
			return pruned, fmt.Errorf("find the next entries: %w", err)
		}

		if len(rows.Values) == 0 {
			return pruned, nil
		}

		sequences := make([]any, len(rows.Values))
		for i, row := range rows.Values {
			sequences[i] = row[0]
		}

		_, err = dbConn.ExecContext(ctx, dbConn.Driver.Rebind(
			"DELETE FROM telescope_entries WHERE sequence IN ("+dbconn.Placeholders(len(sequences))+")",
		), sequences...)
		if err != nil {
			return pruned, fmt.Errorf("delete %d entries: %w", len(sequences), err)
		}

		pruned += len(sequences)
	}
}
