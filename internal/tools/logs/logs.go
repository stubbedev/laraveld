// Package logs has the tool that reads what an app and its laraveld parts
// logged.
package logs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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

	Source source `json:"source,omitzero" jsonschema:"Which log to read."`
	Name   string `json:"name,omitzero"   jsonschema:"dev: the part, e.g. serve. Default: every part."`
	Level  string `json:"level,omitzero"  jsonschema:"app: only this level, e.g. ERROR."`
	Limit  int    `json:"limit,omitzero"  jsonschema:"Most entries or lines to return."                maximum:"200" minimum:"1"`
}

// Register adds the tool to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "logs",
		Description: "Read the app's logs. source=app tails the newest log file of the configured channel (single or " +
			"daily driver, else storage/logs/laravel*.log) with an optional level filter; source=error returns the most " +
			"recent error-level entry; source=browser tails storage/logs/browser.log (frontend); source=dev tails the " +
			"output of the parts `laraveld up`, `serve`, `queue`, `ws` or `run` runs (all parts, each line prefixed " +
			"`name | `, or one with name).",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, logsArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(),
		Source: sourceApp, Name: "", Level: "", Limit: defaultLimit,
	}, reader{apps: apps}.logs)
}

// reader reads the logs of the workspace's apps.
type reader struct{ apps *workspace.Workspace }

// isErrorLevel reports whether a Monolog level is error-or-worse.
func isErrorLevel(level string) bool {
	switch level {
	case "ERROR", "CRITICAL", "ALERT", "EMERGENCY":
		return true
	default:
		return false
	}
}

// appLogPath returns the newest file the app actually logs to. It reads
// config/logging.php to honor a custom LOG_CHANNEL / path (including a `stack`
// that fans out to single/daily channels); if that can't be resolved it falls
// back to the default storage/logs/laravel*.log glob.
func appLogPath(proj *laravel.Project) string {
	if globs := configuredLogGlobs(proj); len(globs) > 0 {
		if path := newestMatch(globs); path != "" {
			return path
		}
	}

	return newestMatch([]string{proj.Path(logsDir, "laravel*.log")})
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

// newestMatch returns the most recently modified file across the given globs,
// or "" when none exist.
func newestMatch(globs []string) string {
	newest, newestNano := "", int64(0)

	for _, glob := range globs {
		matches, _ := filepath.Glob(glob)
		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil {
				continue
			}

			if modNano := info.ModTime().UnixNano(); newest == "" || modNano >= newestNano {
				newest, newestNano = match, modNano
			}
		}
	}

	return newest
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
		return browserLog(proj, args.Limit)
	case sourceApp, sourceError:
		return appLog(proj, args)
	default:
		return mcptool.Refusal("Unknown source " + string(args.Source) + "."), nil
	}
}

// appLog serves source=app (filtered tail) and source=error (last error-level
// entry) from the newest application log.
func appLog(proj *laravel.Project, args logsArgs) (mcptool.Result, error) {
	path := appLogPath(proj)
	if path == "" {
		return mcptool.Text(
			"No application log file found (checked config/logging.php and storage/logs/laravel*.log).",
		), nil
	}

	raw, err := tailBytes(path, maxLogTail)
	if err != nil {
		return mcptool.Result{}, err
	}

	entries := parseLogEntries(string(raw))

	if args.Source == sourceError {
		return lastErrorEntry(entries), nil
	}

	entries = filterLogLevel(entries, strings.ToUpper(args.Level))

	entries = lastN(entries, args.Limit)
	if len(entries) == 0 {
		return mcptool.Text("No matching log entries."), nil
	}

	return mcptool.Data(entries), nil
}

func lastErrorEntry(entries []logEntry) mcptool.Result {
	for _, entry := range slices.Backward(entries) {
		if isErrorLevel(entry.Level) {
			return mcptool.Data(entry)
		}
	}

	return mcptool.Text("No error-level entries found in the log tail.")
}

// filterLogLevel keeps only entries at level; an empty level keeps all.
func filterLogLevel(entries []logEntry, level string) []logEntry {
	if level == "" {
		return entries
	}

	return slices.DeleteFunc(entries, func(entry logEntry) bool { return entry.Level != level })
}

func browserLog(proj *laravel.Project, limit int) (mcptool.Result, error) {
	path := proj.Path(logsDir, browserLogFile)

	raw, err := tailBytes(path, maxLogTail)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return mcptool.Text(
				"No browser log at " + logsDir + "/" + browserLogFile + ". Frontend logging is not set up.",
			), nil
		}

		return mcptool.Result{}, err
	}

	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")

	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}

	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return mcptool.Text("Browser log is empty."), nil
	}

	return mcptool.Text(strings.Join(lines, "\n")), nil
}
