// Package logs has the tool that reads what an app and its laraveld parts
// logged.
package logs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	defaultLimit   = 50
	browserLogFile = "browser.log"
	logsDir        = "storage/logs"
	keyPath        = "path"
)

// logDriver is a log channel's driver as config/logging.php names it.
type logDriver string

// The log drivers whose files the tool reads.
const (
	logStack  logDriver = "stack"
	logSingle logDriver = "single"
	logDaily  logDriver = "daily"
)

// source is where the tool reads log entries from.
type source string

// The sources the tool reads.
const (
	sourceApp     source = "app"
	sourceError   source = "error"
	sourceBrowser source = "browser"
	sourceDev     source = "dev"
)

// Values are the sources the tool reads.
func (source) Values() []string {
	return []string{string(sourceApp), string(sourceError), string(sourceBrowser), string(sourceDev)}
}

//nolint:lll // struct tags cannot be wrapped
type logsArgs struct {
	workspace.AppArgs
	mcptool.Rendering
	mcptool.Paging

	Source source `json:"source,omitzero" jsonschema:"Which log to read."`
	Name   string `json:"name,omitzero"   jsonschema:"dev: the part, e.g. serve. Default: every part."`
	Level  level  `json:"level,omitzero"  jsonschema:"app: the least severe level to show."`
	Search string `json:"search,omitzero" jsonschema:"Only entries or lines containing this text."`
	Full   bool   `json:"full,omitzero"   jsonschema:"app: whole messages with their stack traces."`
	Limit  int    `json:"limit,omitzero"  jsonschema:"Most entries or lines to return."                maximum:"200" minimum:"1"`
}

// Register adds the tool to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "logs",
		Description: "Read the app's logs. source=app tails the newest log file of the configured channel (single or " +
			"daily driver, else storage/logs/laravel*.log), long messages and stack traces shortened unless full; " +
			"source=error returns the most recent entry of level error or worse, whole; " +
			"source=browser tails storage/logs/browser.log (frontend); source=dev tails the output of the " +
			"parts `laraveld up`, `serve`, `queue`, `ws` or `run` runs (all parts, each line prefixed `name | `, or one " +
			"with name).",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, logsArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(),
		Source: sourceApp, Name: "", Level: levelDebug, Search: "", Full: false, Limit: defaultLimit,
	}, reader{apps: apps}.logs)
}

// reader reads the logs of the workspace's apps.
type reader struct{ apps *workspace.Workspace }

// appLogFiles are the files the app logs to, the newest first. It reads
// config/logging.php to honor a custom LOG_CHANNEL / path (including a `stack`
// that fans out to single/daily channels); if that names no file that exists
// it falls back to the default storage/logs/laravel*.log glob.
func appLogFiles(proj *laravel.Project) []string {
	if files := newestFirst(configuredLogGlobs(proj)); len(files) > 0 {
		return files
	}

	return newestFirst([]string{proj.Path(logsDir, "laravel*.log")})
}

// configuredLogGlobs resolves the default channel from config/logging.php into
// the glob(s) of files it writes. Returns nil when logging isn't file-based or
// the config can't be read statically.
func configuredLogGlobs(p *laravel.Project) []string {
	logging := p.ConfigMap("logging")
	if logging == nil {
		return nil
	}

	channels := loosejson.Map(logging["channels"])

	var globs []string
	for _, path := range channelLogPaths(channels, laravel.PHPString(logging["default"]), map[string]bool{}) {
		// single → the exact file; daily → laravel.log rotated to laravel-DATE.log.
		globs = append(globs, path, dailyGlob(path))
	}

	return globs
}

// channelLogPaths collects the file paths a channel writes to, expanding a
// `stack` driver into its member channels. seen guards against cycles.
func channelLogPaths(channels map[string]any, name string, seen map[string]bool) []string {
	if name == "" || seen[name] {
		return nil
	}

	seen[name] = true

	channel := loosejson.Map(channels[name])
	if channel == nil {
		return nil
	}

	switch logDriver(laravel.PHPString(channel[laravel.DriverKey])) {
	case logSingle, logDaily:
		if path, ok := channel[keyPath].(string); ok && path != "" {
			return []string{path}
		}

		return nil
	case logStack:
		return stackChannelPaths(channels, channel, seen)
	default:
		return nil
	}
}

// stackChannelPaths expands a `stack` channel's members into their paths.
func stackChannelPaths(channels, stack map[string]any, seen map[string]bool) []string {
	var out []string

	for _, member := range loosejson.List(stack["channels"]) {
		if sub, ok := member.(string); ok {
			out = append(out, channelLogPaths(channels, sub, seen)...)
		}
	}

	return out
}

// dailyGlob turns "/logs/laravel.log" into "/logs/laravel-*.log" to match the
// date-suffixed files the daily driver writes.
func dailyGlob(path string) string {
	ext := filepath.Ext(path)

	return strings.TrimSuffix(path, ext) + "-*" + ext
}

// newestFirst are the files globs match, the most recently modified first.
func newestFirst(globs []string) []string {
	modified := map[string]int64{}

	for _, glob := range globs {
		matches, _ := filepath.Glob(glob)
		for _, match := range matches {
			info, err := os.Stat(match)
			if err == nil {
				modified[match] = info.ModTime().UnixNano()
			}
		}
	}

	return slices.SortedFunc(maps.Keys(modified), func(a, b string) int {
		return cmp.Or(cmp.Compare(modified[b], modified[a]), cmp.Compare(b, a))
	})
}

func (r reader) logs(_ context.Context, proj *laravel.Project, args logsArgs) (mcptool.Result, error) {
	switch args.Source {
	case sourceDev:
		dir, err := r.apps.RuntimeDir(proj.Root())
		if err != nil {
			return mcptool.Result{}, fmt.Errorf("find the dev logs: %w", err)
		}

		return devLog(dir, args)
	case sourceBrowser:
		return browserLog(proj, args)
	case sourceApp, sourceError:
		return appLog(proj, args)
	default:
		return mcptool.Refusal("Unknown source " + string(args.Source) + "."), nil
	}
}

var errLogGone = errors.New("the log the cursor points into is gone; leave the cursor out to start over")

// appLog serves source=app and source=error (one error-level entry at a time)
// from the newest application log.
func appLog(proj *laravel.Project, args logsArgs) (mcptool.Result, error) {
	files := appLogFiles(proj)
	if len(files) == 0 {
		return mcptool.Text(
			"No application log file found (checked config/logging.php and storage/logs/laravel*.log).",
		), nil
	}

	position, err := mcptool.Resume(args.Paging, filePosition{File: files[0], End: endOfFile})
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the log: %w", err)
	}

	if !slices.Contains(files, position.File) {
		return mcptool.Result{}, fmt.Errorf("%w: %s", errLogGone, position.File)
	}

	read, err := readWindow(position)
	if err != nil {
		return mcptool.Result{}, err
	}

	least, answer := args.Level, args.listing

	if args.Source == sourceError {
		args.Limit = 1
		least = levelError
		answer = func(entries []logEntry) mcptool.Result { return mcptool.Data(entries[0]) }
	}

	return read.page(args, parseLogEntries(read.text), func(entry logEntry) bool {
		return least.admits(entry.Level) && matching(entry.Message, args.Search)
	}, answer), nil
}

// listing shows entries, shortened unless a asks for them in full.
func (a logsArgs) listing(entries []logEntry) mcptool.Result {
	if !a.Full {
		for i, entry := range entries {
			entries[i] = entry.shortened()
		}
	}

	return mcptool.Data(entries)
}

func browserLog(proj *laravel.Project, args logsArgs) (mcptool.Result, error) {
	path := proj.Path(logsDir, browserLogFile)

	position, err := mcptool.Resume(args.Paging, filePosition{File: path, End: endOfFile})
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the browser log: %w", err)
	}

	read, err := readWindow(filePosition{File: path, End: position.End})
	if errors.Is(err, fs.ErrNotExist) {
		return mcptool.Text(
			"No browser log at " + logsDir + "/" + browserLogFile + ". Frontend logging is not set up.",
		), nil
	}

	if err != nil {
		return mcptool.Result{}, err
	}

	if read.start == 0 && strings.TrimSpace(read.text) == "" {
		return mcptool.Text("Browser log is empty."), nil
	}

	return read.page(args, read.lines(), func(entry logEntry) bool {
		return matching(entry.Message, args.Search)
	}, func(entries []logEntry) mcptool.Result {
		lines := make([]string, len(entries))
		for i, entry := range entries {
			lines[i] = entry.Message
		}

		return mcptool.Text(strings.Join(lines, "\n"))
	}), nil
}
