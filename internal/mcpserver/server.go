// Package mcpserver serves the tools for local Laravel apps to MCP clients,
// over stdio or HTTP.
package mcpserver

import (
	"context"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/tools/database"
	"github.com/stubbedev/laraveld/internal/tools/devtools"
	"github.com/stubbedev/laraveld/internal/tools/docs"
	"github.com/stubbedev/laraveld/internal/tools/doctor"
	"github.com/stubbedev/laraveld/internal/tools/inspect"
	"github.com/stubbedev/laraveld/internal/tools/logs"
	"github.com/stubbedev/laraveld/internal/tools/state"
	"github.com/stubbedev/laraveld/internal/tools/telemetry"
	"github.com/stubbedev/laraveld/internal/workspace"
	"github.com/stubbedev/laraveld/version"
)

// Transport is how Run talks to its clients: Stdio or HTTP.
type Transport interface {
	serve(ctx context.Context, tools toolServer) error
}

// toolServer serves the tool calls of every session.
type toolServer struct {
	tools []mcptool.Tool
	// token, when set, is what an HTTP client has to present.
	token string
}

const tokenEnv = "LARAVELD_TOKEN" //nolint:gosec // G101: the name of the env var carrying the token, not a credential

func newToolServer(process workspace.Process) (toolServer, error) {
	apps, err := workspace.New(process)
	if err != nil {
		return toolServer{}, fmt.Errorf("set up the MCP tools: %w", err)
	}

	var set mcptool.Set

	inspect.Register(&set, apps)
	doctor.Register(&set, apps)
	database.Register(&set, apps)
	state.Register(&set, apps)
	telemetry.Register(&set, apps)
	logs.Register(&set, apps)
	devtools.Register(&set, apps)
	docs.Register(&set, apps, docs.SiteOf(process.Getenv))

	tools, err := set.Tools()
	if err != nil {
		return toolServer{}, fmt.Errorf("set up the MCP tools: %w", err)
	}

	return toolServer{tools: tools, token: process.Getenv(tokenEnv)}, nil
}

// session builds one session's mcp.Server with every tool.
func (s toolServer) session() *mcp.Server {
	// The SDK defaults are what we want for everything but the instructions.
	opts := new(mcp.ServerOptions)
	opts.Instructions = serverInstructions

	srv := mcp.NewServer(&mcp.Implementation{
		Name:        version.Name,
		Title:       "",
		Description: "",
		Version:     version.Version,
		WebsiteURL:  "",
		Icons:       nil,
	}, opts)
	for _, tool := range s.tools {
		srv.AddTool(tool.Definition, tool.Call)
	}

	return srv
}

// Stdio serves one MCP session over a pair of streams, normally the process's
// stdin and stdout. In is closed when the session ends, which also unblocks a
// pending read on shutdown; Out is left open. Once In ends, the session lasts
// until every request read has been answered.
type Stdio struct {
	In  io.ReadCloser
	Out io.Writer
}

func (s Stdio) serve(ctx context.Context, tools toolServer) error {
	transport := drainingTransport{
		io:    &mcp.IOTransport{Reader: s.In, Writer: unclosedWriter{s.Out}, MaxLineLength: 0},
		clock: clock.System{},
		drain: stdioDrain,
	}

	err := tools.session().Run(ctx, transport)
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("stdio MCP session: %w", err)
	}

	return nil
}

type unclosedWriter struct{ io.Writer }

func (unclosedWriter) Close() error { return nil }

// Run serves the MCP tools of process over transport until ctx is done or, on
// stdio, the client goes away. Both are a clean end and return nil.
func Run(ctx context.Context, process workspace.Process, transport Transport) error {
	tools, err := newToolServer(process)
	if err != nil {
		return err
	}

	return transport.serve(ctx, tools)
}

// serverInstructions is the MCP initialize instructions text: one line per
// entry, each newline-terminated.
const serverInstructions = "# laraveld\n" +
	"\n" +
	"Local Laravel development tooling. Inspect a Laravel app's packages, database, routes, config, logs, " +
	"and (when installed) Telescope telemetry. Prefer these tools over shelling out to `php artisan`, " +
	"`mysql`, or reading files by hand.\n" +
	"\n" +
	"## Project root\n" +
	"- Every tool operates on one Laravel app, resolved from the MCP workspace root (or the `X-Mcp-Root` " +
	"HTTP header), falling back to the working directory. Over HTTP, set `X-Mcp-Root` per request to " +
	"target different repos/worktrees from a single server.\n" +
	"\n" +
	"## Tools\n" +
	"- `doctor` — health-check: missing .env/APP_KEY, stale config/route/event caches, DB connectivity, " +
	"vulnerable composer packages.\n" +
	"- `profile` — per-request profiling from Clockwork/Debugbar: timing, query breakdown, slowest queries, " +
	"N+1 detection.\n" +
	"- `state` — live cache entries and queue/failed jobs (`kind=cache|queue`; database / redis / file " +
	"backends).\n" +
	"- `app_info` — PHP/Laravel versions and installed composer packages.\n" +
	"- `db_connections` / `db_schema` / `db_query` — inspect the database directly (read-only SQL).\n" +
	"- `models` — discover Eloquent models (table, fillable, casts, relationships) across app/, Modules/, " +
	"src/.\n" +
	"- `logs` — application + frontend logs (`source=app|error|browser`), and the output of the parts " +
	"`laraveld up` runs (`source=dev`, `name`).\n" +
	"- `dev_status` / `dev_restart` — what `laraveld up`, `serve`, `queue`, `ws` or `run` runs for the app " +
	"and in which state, with ports, pids and queue backlogs; restart parts and wait until they run again.\n" +
	"- `routes` / `config` / `absolute_url` — route, config, and URL introspection.\n" +
	"- `artisan` — run allowlisted read-only artisan commands (about, db:show, migrate:status, " +
	"queue:failed, …).\n" +
	"- `docs_search` — search version-matched Laravel-ecosystem docs.\n" +
	"- `telescope` — query Telescope telemetry (requests, queries, exceptions, jobs, …) when Telescope is " +
	"installed; degrades cleanly when it is not. `telescope_prune` clears old entries.\n" +
	"- `tinker` — execute arbitrary PHP in the app context when laravel/tinker is installed; degrades " +
	"cleanly when it is not.\n" +
	"\n" +
	"## Notes\n" +
	"- `db_query` is read-only (SELECT/SHOW/EXPLAIN/DESCRIBE only).\n" +
	"- For historical \"what ran\" data (past queries, exceptions, jobs) use `telescope`; for live state " +
	"use `db_query`/`db_schema`.\n"
