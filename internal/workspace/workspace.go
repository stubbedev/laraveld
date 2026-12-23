// Package workspace finds the Laravel app a tool call is about and loads it
// under the environment the call names.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/rundir"
)

// Process is what the workspace reads of the process it runs in: its
// environment, as os.LookupEnv does, its working directory and the time.
type Process struct {
	LookupEnv  func(key string) (string, bool)
	WorkingDir func() (string, error)
	Clock      clock.Clock
}

// Getenv is the environment variable key, empty when it is not set.
func (p Process) Getenv(key string) string {
	value, _ := p.LookupEnv(key)

	return value
}

// Workspace is what tool calls share beyond their arguments: the process and
// the parsed-file caches, built once.
type Workspace struct {
	process   Process
	stateHome string
	cache     *laravel.Cache
	configs   *devconfig.Cache
}

// New is the workspace of process.
func New(process Process) (*Workspace, error) {
	stateHome, err := rundir.StateHome(process.Getenv)
	if err != nil {
		return nil, fmt.Errorf("resolve the state home: %w", err)
	}

	return &Workspace{
		process: process, stateHome: stateHome, cache: laravel.NewCache(), configs: devconfig.NewCache(),
	}, nil
}

// Now is the current time.
func (w *Workspace) Now() time.Time { return w.process.Clock.Now() }

// RuntimeDir is where the laraveld commands that run for the app at root keep
// their state.
func (w *Workspace) RuntimeDir(root string) (string, error) {
	dir, err := rundir.Dir(w.stateHome, root)
	if err != nil {
		return "", fmt.Errorf("locate the runtime directory of %s: %w", root, err)
	}

	return dir, nil
}

// AppArgs are the arguments every tool that works on one app takes.
type AppArgs struct {
	Env string `json:"env,omitzero" jsonschema:"Environment, e.g. testing. Default: the live app."`
}

func (a AppArgs) environment() string { return a.Env }

// LiveApp selects the app's own environment.
func LiveApp() AppArgs { return AppArgs{Env: ""} }

type appScoped interface{ environment() string }

// AppHandler answers one call of a tool that works on proj.
type AppHandler[A any] func(ctx context.Context, proj *laravel.Project, args A) (mcptool.Result, error)

// AddTool defines a tool that works on the app the call is about, loaded
// under the environment its arguments name.
func AddTool[A appScoped](apps *Workspace, set *mcptool.Set, spec mcptool.Spec, defaults A, handle AppHandler[A]) {
	mcptool.Add(
		set,
		spec,
		defaults,
		func(ctx context.Context, req *mcp.CallToolRequest, args A) (mcptool.Result, error) {
			proj, err := apps.Project(ctx, req, args.environment())
			if err != nil {
				return mcptool.Result{}, err
			}

			return handle(ctx, proj, args)
		},
	)
}

// Project is the app the call is about under envName, as Root finds it, with
// the PHP command of its laraveld.yaml.
func (w *Workspace) Project(ctx context.Context, req *mcp.CallToolRequest, envName string) (*laravel.Project, error) {
	root, err := w.Root(ctx, req)
	if err != nil {
		return nil, err
	}

	app := App{Root: root, Env: envName}

	cfg, _, err := w.Config(app)
	if err != nil {
		return nil, err
	}

	project, err := w.Open(app, cfg.PHP)
	if err != nil {
		return nil, err
	}

	if cached, isCached := project.CachedConfigFile(); isCached && envName != "" {
		return nil, fmt.Errorf("%w: env %q would be ignored for %s; run `php artisan config:clear` first",
			errConfigCached, envName, cached)
	}

	return project, nil
}

var errConfigCached = errors.New("the app's config is cached")

// App is a Laravel app at Root under the environment Env, as
// laravel.Options.EnvName selects it.
type App struct {
	Root string
	Env  string
}

// Config is the laraveld.yaml of app and the files it was merged from.
func (w *Workspace) Config(app App) (devconfig.Config, []string, error) {
	cfg, files, err := w.configs.Load(app.Root, app.Env)
	if err != nil {
		return devconfig.Config{}, files, fmt.Errorf("load %s: %w", devconfig.FileName, err)
	}

	return cfg, files, nil
}

// Open loads app, running artisan under php unless the process's environment
// overrides it. An env file phpdotenv rejects is an error wrapping
// laravel.ErrInvalidEnvFile.
func (w *Workspace) Open(app App, php devconfig.Command) (*laravel.Project, error) {
	command, err := devconfig.PHPCommand(w.process.Getenv, php)
	if err != nil {
		return nil, fmt.Errorf("choose the PHP command: %w", err)
	}

	project, err := laravel.New(app.Root, laravel.Options{
		EnvName: app.Env, PHP: command, Cache: w.cache, ProcessEnv: w.process.LookupEnv,
	})
	if err != nil {
		return nil, fmt.Errorf("load the Laravel app: %w", err)
	}

	return project, nil
}

// Root picks the Laravel app root for the in-flight call from the MCP
// roots (header-pinned or session), falling back to the process working
// directory. It prefers a root that actually looks like a Laravel app.
func (w *Workspace) Root(ctx context.Context, req *mcp.CallToolRequest) (string, error) {
	var candidates []string

	for _, r := range resolveRoots(ctx, req) {
		if p := r.path(); p != "" {
			candidates = append(candidates, p)
		}
	}

	cwd, err := w.process.WorkingDir()
	if err == nil {
		candidates = append(candidates, cwd)
	}

	// First, a candidate that is a Laravel app.
	for _, candidate := range candidates {
		if laravel.IsRoot(candidate) {
			abs, _ := filepath.Abs(candidate)

			return abs, nil
		}
	}
	// Else the first existing directory (lets tools give a precise error).
	for _, candidate := range candidates {
		info, statErr := os.Stat(candidate)
		if statErr == nil && info.IsDir() {
			abs, _ := filepath.Abs(candidate)

			return "", fmt.Errorf("%s %w", abs, errLaravelNotApp)
		}
	}

	return "", errLaravelNoRoot
}

// Root resolution failures, worded as the fix the user should make.
var (
	errLaravelNotApp = errors.New(
		"does not look like a Laravel app (no artisan/composer.json); " +
			"set the MCP root or X-Mcp-Root header to the app directory",
	)
	errLaravelNoRoot = errors.New(
		"no Laravel project root found; run from the app directory, or set the MCP root / X-Mcp-Root header",
	)
)
