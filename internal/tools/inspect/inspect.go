// Package inspect has the tools that read an app's code and settings, and the
// ones that run its artisan.
package inspect

import (
	"strings"

	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// keyNote is the result key of a remark on the rest of an answer.
const keyNote = "note"

// Register adds the tools to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "app_info",
		Description: "Report the Laravel app's PHP version, Laravel version, environment (APP_NAME/APP_ENV from the " +
			"env, app_debug as the boolean config('app.debug')), whether Telescope is installed, and the installed " +
			"composer packages with versions. Read from composer.lock, the env and config/app.php; no app boot.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, appInfoArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON()}, appInfo)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "routes",
		Description: "List the app's registered routes via `php artisan route:list --json`. Optionally filter by path, " +
			"method, or route name (substring match). Each controller action also gets a best-effort `action_file` " +
			"(relative path:line) resolved via composer PSR-4, for jumping straight to the handler.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, routesArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Path: "", Method: "", Name: "",
	}, routes)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "config",
		Description: "Read a Laravel config value by dotted key (e.g. \"app.name\", \"database.connections\", or a file " +
			"name like \"app\"). Parses config/*.php natively (no PHP execution) and resolves env() against .env. Omit " +
			"`key` to list available config files.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, configArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Key: ""}, configValue)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "absolute_url",
		Description: "Build an absolute URL from APP_URL. Provide `path` for a raw path, or `route` for a named route's " +
			"URI (no parameter substitution).",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, absoluteURLArgs{AppArgs: workspace.LiveApp(), Path: "", Route: ""}, absoluteURL)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "models",
		Description: "Discover Eloquent models by parsing the app's PHP (no execution). Scans app/, Modules/, " +
			"app/Modules/, and src/ for model classes regardless of namespace/folder. Omit `model` for a summary list; " +
			"pass a name or class substring for full table, fillable, guarded, casts, and relationships. Each model also " +
			"reports its `factory` path when database/factories/<Name>Factory.php exists.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, modelsArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Model: ""}, models)

	registerCommands(set, apps)
}

// registerCommands adds the tools that run artisan on the caller's behalf.
func registerCommands(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "artisan",
		Description: "Run an allowlisted READ-ONLY artisan command and return its output. Allowed: " +
			strings.Join(artisanAllowlist(), ", ") + ". Use `tinker` to change state.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, artisanArgs{AppArgs: workspace.LiveApp(), Command: "", Args: nil}, artisan)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "tinker",
		Description: "Execute arbitrary PHP in the app context. Use this instead of shelling out to `php artisan tinker " +
			"--execute` yourself: it targets the correct app root and returns clean stdout. Needs laravel/tinker.",
		Effect: mcptool.Destroys,
		Reach:  mcptool.Local,
	}, tinkerArgs{AppArgs: workspace.LiveApp(), Code: ""}, tinker)
}
