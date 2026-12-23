// Package mcpserver serves the tools for local Laravel apps to MCP clients,
// over stdio or HTTP.
package mcpserver

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"
	"sync"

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

	ctx, cancel := context.WithCancel(ctx)

	idle := newIdleWatch(process.Clock, debug.FreeOSMemory)
	for i, tool := range tools.tools {
		tools.tools[i] = idle.report(tool)
	}

	var watching sync.WaitGroup

	watching.Go(func() { idle.run(ctx) })

	err = transport.serve(ctx, tools)

	cancel()
	watching.Wait()

	return err
}

// serverInstructions is the MCP initialize instructions text: what the tool
// descriptions, which every client also gets, cannot say one by one.
const serverInstructions = "# laraveld\n" +
	"\n" +
	"Local Laravel development tooling. Prefer these tools over shelling out to `php artisan` or `mysql`, or " +
	"reading logs and config files by hand.\n" +
	"\n" +
	"## Which app\n" +
	"- Every tool operates on one Laravel app, resolved from the MCP workspace root (or the `X-Mcp-Root` " +
	"HTTP header), falling back to the working directory. Over HTTP, set `X-Mcp-Root` per request to " +
	"target different repos/worktrees from a single server.\n" +
	"- `env` picks the app's environment: `env=testing` reads the test database and settings.\n" +
	"\n" +
	"## Where to start\n" +
	"- Something is broken: `logs` with `source=error`, then `doctor`.\n" +
	"- A request is slow or wrong: `profile` finds N+1 and slow queries; `telescope` with the `request_id` of " +
	"an entry lists all that request did.\n" +
	"- Finding code: `routes` with `path` gives the controller's file and line, `models` a model's table, " +
	"casts and relations, `db_schema` the real columns.\n" +
	"- The dev server or a worker misbehaves: `dev_status`, then `logs` with `source=dev`; `dev_restart` " +
	"waits until the parts run again.\n" +
	"\n" +
	"## Notes\n" +
	"- A list with more to show ends in a `next_cursor`: repeat the call with it as `cursor` for the next page, or " +
	"narrow the filters.\n" +
	"- `db_query` and `artisan` only read. `tinker` can change state.\n" +
	"- `telescope` is what happened in the past; `state`, `db_query` and `db_schema` are how it is now.\n"
