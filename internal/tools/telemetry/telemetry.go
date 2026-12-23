// Package telemetry has the tools that read what a Laravel app recorded about
// its requests: Telescope entries, and Clockwork and Debugbar files.
package telemetry

import (
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// storageDir is where the recorders that write files keep them, relative to
// the app root.
const storageDir = "storage"

// reader reads recordings as of the workspace's clock.
type reader struct{ apps *workspace.Workspace }

// Register adds the tools to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	recordings := &reader{apps: apps}
	configured := storageArgs{Connection: ""}

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "profile",
		Description: "Per-request profiling: total time, query breakdown, slowest queries, and N+1 detection " +
			"(statements that ran 2+ times after normalizing bound values). Reads from Telescope (telescope_entries, " +
			"grouped by request) or, when present, the Clockwork/Debugbar storage files. No app boot; says so when no " +
			"profiler is available.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, profileArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(), storageArgs: configured,
		Source: "", Limit: profileDefaultLimit,
	}, profile)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "telescope",
		Description: "Query Laravel Telescope telemetry directly from the telescope_entries table: what happened in the " +
			"past. Requires Telescope installed with the database storage driver, and says so otherwise. With `id`, " +
			"returns one entry's full content; otherwise lists the newest entries the filters select. `request_id` alone " +
			"lists everything one request, job or command did.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, telescopeArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(), storageArgs: configured,
		Type: "", ID: "", Limit: telescopeDefaultLimit, Slow: false, SinceHours: 0, Tag: "", RequestID: "",
	}, recordings.telescope)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name:        "telescope_prune",
		Description: "Delete Telescope entries older than the given number of hours. Confirm with the user first.",
		Effect:      mcptool.Destroys,
		Reach:       mcptool.Local,
	}, pruneArgs{
		AppArgs: workspace.LiveApp(), storageArgs: configured, Hours: telescopePruneDefaultHours,
	}, recordings.prune)
}
