package telemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/telescope"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	telescopeDefaultLimit      = 50
	telescopePruneDefaultHours = 24
	// telescopeSlowTag is the tag Telescope gives a query slower than the
	// app's threshold.
	telescopeSlowTag = "slow"
)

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
	store, err := openTelescope(ctx, proj, args.Connection)
	if errors.Is(err, telescope.ErrUnavailable) {
		return telescopeUnavailable(proj), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	defer func() { _ = store.Close() }()

	if args.ID != "" {
		return telescopeEntryByID(ctx, store, args.ID)
	}

	before, err := mcptool.Resume(args.Paging, newestSequence)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the list: %w", err)
	}

	found, err := store.Newest(ctx, args.filter(before, appTime(proj, r.apps.Now())), args.Limit+1)
	if err != nil {
		return mcptool.Result{}, err //nolint:wrapcheck // the store says what it was reading
	}

	if len(found) == 0 {
		return mcptool.Text("No matching Telescope entries found."), nil
	}

	page := found[:min(len(found), args.Limit)]
	entries := make([]telescopeEntry, len(page))

	for i, entry := range page {
		entries[i] = shownEntry(entry)
		entries[i].Content = outline(entries[i].Content)
	}

	return mcptool.Paged(args.Paging, mcptool.Page[telescopeEntry]{
		Rows: entries, More: len(page) < len(found),
		After: func(count uint64) any { return page[count-1].Sequence },
		Answer: func(rows []telescopeEntry) mcptool.Result {
			return mcptool.Data(rows).WithNote("Nested and long content is shortened; pass `id` for an entry's all.")
		},
	}), nil
}

// newestSequence is the position of a list that starts at the newest entry.
const newestSequence uint64 = 0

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

func telescopeEntryByID(ctx context.Context, store *telescope.Store, uuid string) (mcptool.Result, error) {
	entry, found, err := store.Find(ctx, uuid)
	if err != nil {
		return mcptool.Result{}, err //nolint:wrapcheck // the store names the entry
	}

	if !found {
		return mcptool.Text("No Telescope entry with uuid " + uuid), nil
	}

	return mcptool.Data(shownEntry(entry)), nil
}

// appTime is now in the app's configured timezone (app.timezone), which is
// the zone Laravel stamps created_at columns in.
func appTime(p *laravel.Project, now time.Time) time.Time {
	loc, err := time.LoadLocation(p.ConfigStringOr("app.timezone", "UTC"))
	if err != nil {
		return now.UTC()
	}

	return now.In(loc)
}

// filter selects the entries a asks for from sequence before down; now anchors
// since_hours, in the zone created_at is stored in.
func (a telescopeArgs) filter(before uint64, now time.Time) telescope.Filter {
	filter := telescope.Filter{Before: before, Type: a.Type.column(), Batch: a.RequestID, Since: "", Tags: nil}

	if a.SinceHours > 0 {
		filter.Since = telescope.TimestampOf(now.Add(-time.Duration(a.SinceHours) * time.Hour))
	}

	if a.Tag != "" {
		filter.Tags = append(filter.Tags, a.Tag)
	}

	if a.Slow {
		filter.Tags = append(filter.Tags, telescopeSlowTag)
	}

	return filter
}

// openTelescope opens the database Telescope writes to, as the connection
// argument or config/telescope.php name it.
func openTelescope(ctx context.Context, proj *laravel.Project, connection string) (*telescope.Store, error) {
	configured, _ := proj.LookupConfigString("telescope.storage.database.connection")

	return telescope.Open(ctx, proj, cmp.Or(connection, configured)) //nolint:wrapcheck // Open says what it opened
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

func shownEntry(entry telescope.Entry) telescopeEntry {
	return telescopeEntry{
		UUID:      entry.UUID,
		RequestID: entry.BatchID,
		Type:      entry.Type,
		CreatedAt: string(entry.CreatedAt),
		Content:   decodeTelescopeContent(entry.Content),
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

type pruneArgs struct {
	workspace.AppArgs
	storageArgs

	Hours int `json:"hours,omitzero" jsonschema:"Delete entries older than this many hours." minimum:"1"`
}

func (r *reader) prune(ctx context.Context, proj *laravel.Project, args pruneArgs) (mcptool.Result, error) {
	store, err := openTelescope(ctx, proj, args.Connection)
	if errors.Is(err, telescope.ErrUnavailable) {
		return telescopeUnavailable(proj), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	defer func() { _ = store.Close() }()

	cutoff := appTime(proj, r.apps.Now()).Add(-time.Duration(args.Hours) * time.Hour)

	pruned, err := store.Prune(ctx, telescope.TimestampOf(cutoff))
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("prune the Telescope entries, %d are deleted: %w", pruned, err)
	}

	return mcptool.Text(fmt.Sprintf("Pruned %d Telescope entries older than %d hours.", pruned, args.Hours)), nil
}
