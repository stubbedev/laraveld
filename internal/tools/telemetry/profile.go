package telemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ajitpratap0/GoSQLX/pkg/gosqlx"
	"github.com/ajitpratap0/GoSQLX/pkg/sql/keywords"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// profile.go reads per-request profiling that Laravel profilers persist to disk
// — Clockwork (storage/clockwork) and Debugbar (storage/debugbar) — and
// normalizes both into one shape: timing plus a query breakdown with N+1
// (duplicate-query) detection. Pure file reads, no app boot. Degrades cleanly
// when neither profiler is recording.

const (
	profileDefaultLimit = 5
	// profileNPlusOneMin is how many runs of one normalized statement make it
	// an N+1 suspect.
	profileNPlusOneMin = 2
	// profileSlowestKeep is how many of the slowest queries a request reports.
	profileSlowestKeep = 3
	// msPerSecond converts Debugbar's second-based timings to milliseconds.
	msPerSecond = 1000
)

const profileNoData = "No profiler data found. Install Clockwork or Debugbar (they write to storage/clockwork " +
	"or storage/debugbar), or install Telescope with a database connection. " +
	"Pass source=telescope to see the underlying error."

type profileReq struct {
	Source     recorder       `json:"source"`
	ID         string         `json:"id,omitempty"`
	Method     string         `json:"method,omitempty"`
	URI        string         `json:"uri,omitempty"`
	Status     any            `json:"status,omitempty"`
	DurationMs float64        `json:"duration_ms,omitempty"`
	Queries    profileQueries `json:"queries"`
}

type profileQueries struct {
	Count    int     `json:"count"`
	TotalMs  float64 `json:"total_ms"`
	NPlusOne []dupQ  `json:"n_plus_one,omitempty"` // queries that ran ≥2× (normalized)
	Slowest  []slowQ `json:"slowest,omitempty"`
	// Unnormalized is set when some queries could only be grouped by their
	// exact text, so an N+1 among them may be missing from NPlusOne.
	Unnormalized *unnormalizedQ `json:"unnormalized,omitempty"`
}

type unnormalizedQ struct {
	Count      int    `json:"count"`
	FirstError string `json:"first_error"`
}

type dupQ struct {
	SQL   string `json:"sql"`
	Count int    `json:"count"`
}

type slowQ struct {
	SQL string  `json:"sql"`
	Ms  float64 `json:"ms"`
}

type rawQuery struct {
	sql string
	ms  float64
	// connection is the Laravel connection the query ran on; empty when the
	// profiler did not record it.
	connection string
}

// dialectFunc finds the SQL dialect of a Laravel connection; an empty name is
// the default connection.
type dialectFunc func(connection string) (keywords.SQLDialect, error)

// projectDialects reads dialects from proj's database config, once per
// connection.
func projectDialects(ctx context.Context, proj *laravel.Project) dialectFunc {
	drivers := map[string]dbconn.Driver{}

	return func(connection string) (keywords.SQLDialect, error) {
		driver, ok := drivers[connection]
		if !ok {
			driver = dbconn.ConnectionDriver(ctx, proj, connection)
			drivers[connection] = driver
		}

		dialect, err := driver.Dialect()
		if err != nil {
			return "", fmt.Errorf("find the dialect of connection %q: %w", connection, err)
		}

		return dialect, nil
	}
}

// profileFileSource is a file-based profiler: where it writes, which entries
// in that directory are recordings, and how to parse one.
type profileFileSource struct {
	dir   string
	keep  func(string) bool
	parse func([]byte, dialectFunc) (profileReq, bool)
}

// recorder is what recorded the requests profile reads.
type recorder string

// The recorders profile reads.
const (
	sourceTelescope recorder = "telescope"
	sourceClockwork recorder = "clockwork"
	sourceDebugbar  recorder = "debugbar"
)

// Values are the recorders profile reads.
func (recorder) Values() []string {
	return []string{string(sourceTelescope), string(sourceClockwork), string(sourceDebugbar)}
}

type profileArgs struct {
	workspace.AppArgs
	mcptool.Rendering
	mcptool.Paging
	storageArgs

	Source recorder `json:"source,omitzero" jsonschema:"Default: whichever recorded."`
	Limit  int      `json:"limit,omitzero"  jsonschema:"Number of recent requests."   maximum:"50" minimum:"1"`
}

func profile(ctx context.Context, proj *laravel.Project, args profileArgs) (mcptool.Result, error) {
	source := args.Source

	autoDetected := source == ""
	if autoDetected {
		source = detectProfileSource(proj)
	}

	if source == sourceTelescope {
		res, err := profileTelescope(ctx, proj, args)
		if err != nil && autoDetected {
			return mcptool.Text(profileNoData), nil
		}

		return res, err
	}

	return profileFromFiles(source, profileFileSourceFor(proj, source), projectDialects(ctx, proj), args)
}

// detectProfileSource prefers file-based profilers (cheap), else falls back to
// Telescope, which records the same data in the database when installed.
func detectProfileSource(proj *laravel.Project) recorder {
	switch {
	case hasProfileData(recordingsDir(proj, sourceClockwork), clockworkKeep):
		return sourceClockwork
	case hasProfileData(recordingsDir(proj, sourceDebugbar), debugbarKeep):
		return sourceDebugbar
	default:
		return sourceTelescope
	}
}

// profileFileSourceFor is where source, a recorder that writes files, keeps
// them.
func profileFileSourceFor(proj *laravel.Project, source recorder) profileFileSource {
	files := profileFileSource{dir: recordingsDir(proj, source), keep: debugbarKeep, parse: parseDebugbar}
	if source == sourceClockwork {
		files.keep, files.parse = clockworkKeep, parseClockwork
	}

	return files
}

func recordingsDir(proj *laravel.Project, source recorder) string {
	return proj.Path(storageDir, string(source))
}

func profileFromFiles(
	source recorder,
	fileSource profileFileSource,
	dialects dialectFunc,
	args profileArgs,
) (mcptool.Result, error) {
	before, err := mcptool.Resume(args.Paging, recording{ModNano: math.MaxInt64, Name: ""})
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the list: %w", err)
	}

	files := recordingsBefore(fileSource, before)
	if len(files) == 0 {
		return mcptool.Text(fmt.Sprintf("No %s recordings in %s/%s.", source, storageDir, source)), nil
	}

	var found []profiled

	for _, file := range files {
		if len(found) > args.Limit {
			break
		}

		// Recordings live in the project's own storage dir; reading them is the point.
		data, err := os.ReadFile(filepath.Join(fileSource.dir, file.Name))
		if err != nil {
			continue
		}

		if req, ok := fileSource.parse(data, dialects); ok {
			found = append(found, profiled{req: req, at: file})
		}
	}

	return profilePage(source, found, args), nil
}

// profiled is a request with the position the page after it starts at.
type profiled struct {
	req profileReq
	at  any
}

// profilePage shows the first of found that args ask for. Found holds one more
// than that when others follow.
func profilePage(source recorder, found []profiled, args profileArgs) mcptool.Result {
	shown := found[:min(len(found), args.Limit)]

	return mcptool.Paged(args.Paging, mcptool.Page[profiled]{
		Rows: shown, More: len(shown) < len(found),
		After: func(count int) any { return shown[count-1].at },
		Answer: func(rows []profiled) mcptool.Result {
			reqs := make([]profileReq, len(rows))
			for i, row := range rows {
				reqs[i] = row.req
			}

			return mcptool.Data(struct {
				Source   recorder     `json:"source"`
				Requests []profileReq `json:"requests"`
			}{source, reqs})
		},
	})
}

// profileTelescope builds the same per-request profile from Telescope's
// telescope_entries (no Clockwork/Debugbar needed): the `request` entry gives
// timing, and the `query` entries for that batch give the query breakdown + N+1.
func profileTelescope(ctx context.Context, proj *laravel.Project, args profileArgs) (mcptool.Result, error) {
	dbConn, err := openTelescope(ctx, proj, args.Connection)
	if errors.Is(err, errTelescopeUnavailable) {
		return telescopeUnavailable(proj), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	defer func() { _ = dbConn.Close() }()

	before, err := mcptool.Resume(args.Paging, newestSequence)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the list: %w", err)
	}

	reqs, err := telescopeRequestProfiles(ctx, dbConn, projectDialects(ctx, proj), before, args.Limit+1)
	if err != nil {
		return mcptool.Result{}, err
	}

	if len(reqs) == 0 {
		return mcptool.Text("No Telescope request entries recorded yet. Make a request, then retry."), nil
	}

	return profilePage(sourceTelescope, reqs, args), nil
}

// telescopeRequestProfiles reads the newest `request` entries, from sequence
// before down, and attaches each one's query breakdown. Empty when Telescope has recorded no requests yet.
func telescopeRequestProfiles(
	ctx context.Context,
	dbConn *dbconn.DB,
	dialects dialectFunc,
	before int64,
	limit int,
) ([]profiled, error) {
	older, qargs := "", []any{limit}
	if before != newestSequence {
		older, qargs = " AND sequence < ?", []any{before, limit}
	}

	reqRows, err := dbconn.Query(ctx, dbConn, dbConn.Driver.Rebind(
		"SELECT batch_id, content, sequence FROM telescope_entries WHERE type = 'request'"+older+
			" ORDER BY sequence DESC LIMIT ?"), qargs...)
	if err != nil {
		return nil, fmt.Errorf("list the recorded requests: %w", err)
	}

	if len(reqRows.Values) == 0 {
		return nil, nil
	}

	batches := make([]string, len(reqRows.Values))
	for i, row := range reqRows.Values {
		batches[i] = fmt.Sprint(row[0])
	}

	raws, err := telescopeBatchQueries(ctx, dbConn, batches)
	if err != nil {
		return nil, err
	}

	reqs := make([]profiled, 0, len(batches))
	for idx, row := range reqRows.Values {
		batch := batches[idx]
		content := loosejson.Map(loosejson.Decode(fmt.Sprint(row[1])))
		reqs = append(reqs, profiled{at: dbconn.Integer(row[2]), req: profileReq{
			Source:     sourceTelescope,
			ID:         batch,
			Method:     laravel.PHPString(content["method"]),
			URI:        laravel.PHPString(content["uri"]),
			Status:     content["response_status"],
			DurationMs: loosejson.Float(content["duration"]),
			Queries:    summarizeQueries(raws[batch], dialects),
		}})
	}

	return reqs, nil
}

// telescopeBatchQueries pulls every query for the given batches in one go,
// grouped per batch (= per request).
func telescopeBatchQueries(ctx context.Context, dbConn *dbconn.DB, batches []string) (map[string][]rawQuery, error) {
	qargs := make([]any, len(batches))
	for i, batch := range batches {
		qargs[i] = batch
	}

	qRows, err := dbconn.Query(ctx, dbConn, dbConn.Driver.Rebind(
		"SELECT batch_id, content FROM telescope_entries WHERE type = 'query' AND batch_id IN ("+dbconn.Placeholders(
			len(batches),
		)+")",
	), qargs...)
	if err != nil {
		return nil, fmt.Errorf("read the queries of the recorded requests: %w", err)
	}

	raws := map[string][]rawQuery{}

	for _, row := range qRows.Values {
		batch := fmt.Sprint(row[0])
		content := loosejson.Map(loosejson.Decode(fmt.Sprint(row[1])))
		raws[batch] = append(raws[batch], rawQuery{
			sql:        laravel.PHPString(content["sql"]),
			ms:         loosejson.Float(content["time"]), // telescope time is ms
			connection: laravel.PHPString(content[laravel.ConnectionKey]),
		})
	}

	return raws, nil
}

func clockworkKeep(name string) bool { return name != "index" && !strings.HasPrefix(name, ".") }
func debugbarKeep(name string) bool  { return strings.HasSuffix(name, ".json") }

func hasProfileData(dir string, keep func(string) bool) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}

	for _, entry := range entries {
		if !entry.IsDir() && keep(entry.Name()) {
			return true
		}
	}

	return false
}

// recording is a file a profiler wrote and when. Recordings are listed from
// the newest, by name within the same instant.
type recording struct {
	ModNano int64  `json:"mod_nano"`
	Name    string `json:"name"`
}

// compareNewest orders recordings from the newest.
func compareNewest(a, b recording) int {
	return cmp.Or(cmp.Compare(b.ModNano, a.ModNano), cmp.Compare(a.Name, b.Name))
}

// recordingsBefore are the recordings of source that follow before in the
// list.
func recordingsBefore(source profileFileSource, before recording) []recording {
	entries, err := os.ReadDir(source.dir)
	if err != nil {
		return nil
	}

	var files []recording

	for _, entry := range entries {
		if entry.IsDir() || !source.keep(entry.Name()) {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		file := recording{ModNano: info.ModTime().UnixNano(), Name: entry.Name()}
		if compareNewest(file, before) > 0 {
			files = append(files, file)
		}
	}

	slices.SortFunc(files, compareNewest)

	return files
}

func parseClockwork(data []byte, dialects dialectFunc) (profileReq, bool) {
	var doc map[string]any

	err := json.Unmarshal(data, &doc)
	if err != nil {
		var none profileReq

		return none, false
	}

	var raws []rawQuery

	for _, query := range loosejson.List(doc["databaseQueries"]) {
		qm := loosejson.Map(query)
		raws = append(raws, rawQuery{
			sql:        laravel.PHPString(qm["query"]),
			ms:         loosejson.Float(qm["duration"]), // clockwork duration is ms
			connection: laravel.PHPString(qm[laravel.ConnectionKey]),
		})
	}

	return profileReq{
		Source:     sourceClockwork,
		ID:         laravel.PHPString(doc["id"]),
		Method:     laravel.PHPString(doc["method"]),
		URI:        laravel.PHPString(doc["uri"]),
		Status:     doc["responseStatus"],
		DurationMs: loosejson.Float(doc["responseDuration"]),
		Queries:    summarizeQueries(raws, dialects),
	}, true
}

func parseDebugbar(data []byte, dialects dialectFunc) (profileReq, bool) {
	var doc map[string]any

	err := json.Unmarshal(data, &doc)
	if err != nil {
		var none profileReq

		return none, false
	}

	meta := loosejson.Map(doc["__meta"])

	var raws []rawQuery

	for _, stmt := range loosejson.List(loosejson.Map(doc["queries"])["statements"]) {
		sm := loosejson.Map(stmt)
		raws = append(raws, rawQuery{
			sql: laravel.PHPString(sm["sql"]),
			ms:  loosejson.Float(sm["duration"]) * msPerSecond, // seconds → ms
			// The statement's own "connection" is a database name.
			connection: laravel.PHPString(loosejson.Map(sm["explain"])[laravel.ConnectionKey]),
		})
	}

	return profileReq{
		Source:     sourceDebugbar,
		ID:         laravel.PHPString(meta["id"]),
		Method:     laravel.PHPString(meta["method"]),
		URI:        laravel.PHPString(meta["uri"]),
		Status:     nil,
		DurationMs: loosejson.Float(loosejson.Map(doc["time"])["duration"]) * msPerSecond, // debugbar time is seconds
		Queries:    summarizeQueries(raws, dialects),
	}, true
}

// normalizeQuery collapses literals, bindings and IN lists so that the same
// statement run with different values groups together — the signal for an N+1.
func normalizeQuery(query rawQuery, dialects dialectFunc) (string, error) {
	dialect, err := dialects(query.connection)
	if err != nil {
		return "", err
	}

	normalized, err := gosqlx.Normalize(query.sql, gosqlx.WithDialect(string(dialect)), gosqlx.WithFingerprintFolding())
	if err != nil {
		return "", fmt.Errorf("normalize %q: %w", query.sql, err)
	}

	return normalized, nil
}

func summarizeQueries(raws []rawQuery, dialects dialectFunc) profileQueries {
	total := 0.0
	for _, query := range raws {
		total += query.ms
	}

	dups, unnormalized := duplicateQueries(raws, dialects)

	return profileQueries{
		Count:        len(raws),
		TotalMs:      total,
		NPlusOne:     dups,
		Slowest:      slowestQueries(raws),
		Unnormalized: unnormalized,
	}
}

// duplicateQueries groups statements by normalized SQL and returns those that
// ran often enough to be an N+1, most repeated first. A statement that cannot
// be normalized is grouped by its exact text and counted in the second result,
// which is nil when there is none.
func duplicateQueries(raws []rawQuery, dialects dialectFunc) ([]dupQ, *unnormalizedQ) {
	var (
		order        []string
		unnormalized *unnormalizedQ
	)

	counts := map[string]int{}

	for _, query := range raws {
		key, err := normalizeQuery(query, dialects)
		if err != nil {
			key = query.sql

			if unnormalized == nil {
				unnormalized = &unnormalizedQ{Count: 0, FirstError: err.Error()}
			}

			unnormalized.Count++
		}

		if counts[key] == 0 {
			order = append(order, key)
		}

		counts[key]++
	}

	var dups []dupQ

	for _, key := range order {
		if counts[key] >= profileNPlusOneMin {
			dups = append(dups, dupQ{SQL: key, Count: counts[key]})
		}
	}

	slices.SortStableFunc(dups, func(a, b dupQ) int { return cmp.Compare(b.Count, a.Count) })

	return dups, unnormalized
}

// slowestQueries returns the few slowest statements that took measurable time.
func slowestQueries(raws []rawQuery) []slowQ {
	slow := slices.Clone(raws)
	slices.SortStableFunc(slow, func(a, b rawQuery) int { return cmp.Compare(b.ms, a.ms) })

	var out []slowQ

	for _, query := range slow[:min(profileSlowestKeep, len(slow))] {
		if query.ms <= 0 {
			break
		}

		out = append(out, slowQ{SQL: query.sql, Ms: query.ms})
	}

	return out
}
