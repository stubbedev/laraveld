// Package devtools has the tools that show and restart what laraveld runs for
// an app.
package devtools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/workspace"
	"github.com/stubbedev/laraveld/version"
)

// restartTimeout leaves the call the time to answer once a restart is given up.
const restartTimeout = mcptool.CallTimeout - 5*time.Second

type stoppedStack struct {
	Running bool   `json:"running"`
	Root    string `json:"root"`
	Start   string `json:"start"`
}

type statusArgs struct {
	workspace.AppArgs
	mcptool.Rendering
}

type restartArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Names []string `json:"names,omitzero" jsonschema:"Parts, e.g. serve or queue:default. Default: every part."`
}

// Register adds the tools to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	running := controller{apps: apps}

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "dev_status",
		Description: "Show what `laraveld up`, `serve`, `queue`, `ws` or `run` runs for the app, from the runtime " +
			"directory those commands keep: each running command, and each part with its state (starting, running, " +
			"backoff, gave_up, stopped), pid, host/port/url, profile, restarts with the last reason, exit code, next " +
			"start, error, and for queue groups the `connection`, `scaling` (`autoscaled` or `fixed`), workers, draining " +
			"workers and, when autoscaled, pending/reserved/delayed jobs (absent for a fixed group, whose backlog " +
			"laraveld does not read). A group on a failover connection runs as one part per connection it lists, named " +
			"queue:<group>:<connection>. With nothing running: {\"running\": false} and the command that starts the stack.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, statusArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON()}, running.status)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "dev_restart",
		Description: "Restart parts of the app's running laraveld stack and wait until they run again: a process is " +
			"stopped and started, a queue group drains its workers, a server that `serve` does not run itself is " +
			"reloaded. Returns the parts' new states. Names come from dev_status; none restarts every part.",
		Effect: mcptool.Changes,
		Reach:  mcptool.Local,
	}, restartArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Names: nil}, running.restart)
}

// controller controls the laraveld commands that run for the workspace's apps.
type controller struct{ apps *workspace.Workspace }

func (c controller) status(_ context.Context, proj *laravel.Project, _ statusArgs) (mcptool.Result, error) {
	dir, err := c.apps.RuntimeDir(proj.Root())
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("find what runs for the app: %w", err)
	}

	return statusOf(dir, proj.Root())
}

func statusOf(dir, root string) (mcptool.Result, error) {
	status, err := rundir.ReadStatus(dir, root)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("read the status of %s: %w", root, err)
	}

	if !status.Running {
		return mcptool.Data(stoppedStack{Running: false, Root: root, Start: startCommand(root)}), nil
	}

	return mcptool.Data(status), nil
}

// startCommand starts the whole stack of the app at root.
func startCommand(root string) string {
	return version.Name + " -C " + strconv.Quote(root) + " up"
}

func (c controller) restart(ctx context.Context, proj *laravel.Project, args restartArgs) (mcptool.Result, error) {
	dir, err := c.apps.RuntimeDir(proj.Root())
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("find what runs for the app: %w", err)
	}

	return restartIn(ctx, dir, proj.Root(), args.Names)
}

func restartIn(ctx context.Context, dir, root string, names []string) (mcptool.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, restartTimeout)
	defer cancel()

	parts, err := rundir.Restart(ctx, dir, names)

	switch {
	case errors.Is(err, rundir.ErrNotRunning):
		return mcptool.Refusal("Nothing runs for " + root + "; start it with `" + startCommand(root) + "`."), nil
	case errors.Is(err, rundir.ErrUnknownPart):
		return mcptool.Refusal("Refused: " + err.Error()), nil
	case err != nil:
		return mcptool.Result{}, fmt.Errorf("restart %s: %w", root, err)
	}

	return mcptool.Data(parts), nil
}
