// Package doctor checks an app for what commonly breaks it: its env file, stale
// caches, database, migrations, vulnerable packages and waiting jobs. A check
// that cannot run is skipped rather than failing the others.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	checkEnvFile     = "env_file"
	checkEnvKeys     = "env_keys"
	checkConfigFile  = "config_file"
	checkEnvironment = "environment"
	checkMigrations  = "migrations"
	checkAudit       = "composer_audit"
	checkWorkers     = "queue_workers"
	checkDatabase    = "database"
	cacheTimeLayout  = "2006-01-02 15:04"
	slowChecksNumber = 4
)

// Status is the outcome of one doctor check.
type Status string

// The outcomes of a doctor check.
const (
	Pass Status = "ok"
	Warn Status = "warn"
	Fail Status = "error"
	// Skip is a check that could not run.
	Skip Status = "skip"
)

// Check is what one check found.
type Check struct {
	Name   string `json:"check"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Report is every check of the app at Root.
type Report struct {
	Root   string  `json:"root"`
	Checks []Check `json:"checks"`
}

// Request is the app doctor checks: the one at Root under the
// environment EnvName, as laravel.Options.EnvName selects it. Audit includes
// composer audit, which needs the network.
type Request struct {
	Root    string
	EnvName string
	Audit   bool
}

// Run checks the app request names as process finds it.
func Run(ctx context.Context, process workspace.Process, request Request) (Report, error) {
	apps, err := workspace.New(process)
	if err != nil {
		return Report{}, fmt.Errorf("set up the checks: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, mcptool.CallTimeout)
	defer cancel()

	return examiner{apps: apps}.examine(ctx, request)
}

type doctorArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Audit bool `json:"audit,omitzero" jsonschema:"Run composer audit for dependency CVEs (network, slower)."`
}

// Register adds the tool to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	mcptool.Add(set, mcptool.Spec{
		Name: "doctor",
		Description: "Health-check the local Laravel app and report what's likely broken: missing .env or empty APP_KEY, " +
			"stale config/route/event caches (which silently ignore source and .env edits), database connectivity, .env " +
			"keys present in .env.example but missing from .env, pending migrations (schema lagging behind migration " +
			"files), known-vulnerable composer packages (composer audit), jobs pending while no `laraveld` worker group " +
			"runs, and laraveld.yaml with the overlays of `env` (laraveld.<env>.yaml, laraveld.local.yaml) validated and " +
			"merged as every laraveld command reads them, each error naming the file, line, column and JSON pointer. A " +
			"check that cannot run, without php, composer or a database, is a skip.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Internet,
	}, doctorArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Audit: true},
		func(ctx context.Context, req *mcp.CallToolRequest, args doctorArgs) (mcptool.Result, error) {
			root, err := apps.Root(ctx, req)
			if err != nil {
				return mcptool.Result{}, fmt.Errorf("find the app to check: %w", err)
			}

			report, err := examiner{apps: apps}.examine(ctx, Request{
				Root: root, EnvName: args.Env, Audit: args.Audit,
			})
			if err != nil {
				return mcptool.Result{}, err
			}

			return mcptool.Data(report), nil
		})
}

// examiner checks the workspace's apps.
type examiner struct{ apps *workspace.Workspace }

// examine checks the app of request. An env file phpdotenv rejects is the env
// file check's error, and an invalid laraveld.yaml the config file check's;
// the probes that need either skip.
func (e examiner) examine(ctx context.Context, request Request) (Report, error) {
	app := workspace.App{Root: request.Root, Env: request.EnvName}

	cfg, files, cfgErr := e.apps.Config(app)
	if cfgErr != nil {
		cfg = devconfig.Defaults()
	}

	var (
		checks []Check
		probes probeSet
	)

	proj, err := e.apps.Open(app, cfg.PHP)

	switch {
	case errors.Is(err, laravel.ErrInvalidEnvFile):
		checks = []Check{{checkEnvFile, Fail, err.Error()}}
		probes = probesSkipped(errNoEnv)
	case err != nil:
		return Report{}, fmt.Errorf("check %s: %w", request.Root, err)
	case cfgErr != nil:
		checks = envChecks(ctx, proj)
		probes = e.probesWithoutPHP(proj)
	default:
		checks = envChecks(ctx, proj)
		probes = e.probes(proj, cfg.Queue)
	}

	checks = slices.Concat(
		checks,
		[]Check{configFileCheck(files, cfgErr)},
		cacheChecks(request.Root),
		slowChecks(ctx, request, probes),
	)

	return Report{Root: request.Root, Checks: checks}, nil
}

var (
	errNoPHP = errors.New(
		"needs the PHP command of a valid " + devconfig.FileName + " (see the " + checkConfigFile + " check)",
	)
	errNoEnv = errors.New("needs a valid env file (see the " + checkEnvFile + " check)")
)

type probeSet struct {
	database   func(context.Context) Check
	migrations func(context.Context) Check
	workers    func(context.Context) Check
}

func (e examiner) probes(proj *laravel.Project, configured devconfig.Queue) probeSet {
	return probeSet{
		database:   func(ctx context.Context) Check { return databaseCheck(ctx, proj) },
		migrations: func(ctx context.Context) Check { return migrationsCheck(ctx, proj) },
		workers:    e.workersProbe(proj, backlogOf(proj, configured, e.apps.Now())),
	}
}

func backlogOf(proj *laravel.Project, configured devconfig.Queue, now time.Time) backlogReader {
	resolved, _, err := queue.DetectGroups(proj, configured).Config()
	if err != nil {
		return func(context.Context) (queueBacklog, error) {
			return queueBacklog{}, fmt.Errorf("plan the backlog probe: %w", err)
		}
	}

	return probeBacklog(proj, resolved, now)
}

func (e examiner) probesWithoutPHP(proj *laravel.Project) probeSet {
	probes := probesSkipped(errNoPHP)
	probes.workers = e.workersProbe(proj, func(context.Context) (queueBacklog, error) {
		return queueBacklog{}, errNoPHP
	})

	return probes
}

// probesSkipped skips every probe for reason.
func probesSkipped(reason error) probeSet {
	skip := func(name string) func(context.Context) Check {
		return func(context.Context) Check { return Check{name, Skip, reason.Error()} }
	}

	return probeSet{
		database:   skip(checkDatabase),
		migrations: skip(checkMigrations),
		workers:    skip(checkWorkers),
	}
}

// envChecks covers the env file Laravel loads, its keys vs
// .env.example, APP_KEY and the environment summary.
func envChecks(ctx context.Context, proj *laravel.Project) []Check {
	var checks []Check

	_, err := os.Stat(proj.Path(proj.EnvFileName()))
	if err != nil {
		checks = append(checks, Check{
			checkEnvFile, Fail,
			proj.EnvFileName() + " missing — copy " + laravel.EnvExample + ", then `php artisan key:generate`",
		})
	} else {
		checks = append(checks, Check{checkEnvFile, Pass, ""})
		checks = append(checks, envKeysCheck(proj)...)
	}

	if proj.Env("APP_KEY", "") == "" {
		checks = append(checks, Check{"app_key", Fail, "APP_KEY empty — run `php artisan key:generate`"})
	} else {
		checks = append(checks, Check{"app_key", Pass, ""})
	}

	return append(checks, environmentCheck(ctx, proj))
}

// environmentCheck sums up APP_ENV, ? when it is unset, and
// config('app.debug') as true or false, false when it is unset, as AppDebug
// reads it: a warning when it could only be read statically, an error when
// it could not be read.
func environmentCheck(ctx context.Context, proj *laravel.Project) Check {
	summary := "APP_ENV=" + proj.EnvOr("APP_ENV", "?") + " " + workspace.AppDebugKey

	debug, note, err := workspace.AppDebug(ctx, proj)
	if err != nil {
		return Check{checkEnvironment, Fail, summary + ": " + err.Error()}
	}

	summary += "=" + strconv.FormatBool(debug)
	if note != "" {
		return Check{checkEnvironment, Warn, summary + ". " + note}
	}

	return Check{checkEnvironment, Pass, summary}
}

// envKeysCheck flags keys present in .env.example but absent from the env
// file Laravel loads — the classic "pulled a branch that added a config var"
// trap. No check when there is no .env.example to compare against.
func envKeysCheck(proj *laravel.Project) []Check {
	example, err := proj.EnvFile(laravel.EnvExample)
	if err != nil {
		return []Check{{checkEnvKeys, Fail, err.Error()}}
	}

	if len(example) == 0 {
		return nil
	}

	env, err := proj.EnvFile(proj.EnvFileName())
	if err != nil {
		return []Check{{checkEnvKeys, Fail, err.Error()}}
	}

	var missing []string

	for key := range example {
		if _, ok := env[key]; !ok {
			missing = append(missing, key)
		}
	}

	if len(missing) == 0 {
		return []Check{{checkEnvKeys, Pass, ""}}
	}

	slices.Sort(missing)

	return []Check{
		{
			checkEnvKeys, Warn,
			"in " + laravel.EnvExample + " but missing from " + proj.EnvFileName() + ": " + strings.Join(missing, ", "),
		},
	}
}

// configFileCheck validates laraveld.yaml and its overlays for the doctor
// call's environment, as every laraveld command reads them.
func configFileCheck(files []string, err error) Check {
	if err != nil {
		return Check{checkConfigFile, Fail, err.Error()}
	}

	if len(files) == 0 {
		return Check{
			checkConfigFile,
			Pass,
			"no " + devconfig.FileName + "; detection and defaults apply",
		}
	}

	return Check{checkConfigFile, Pass, "valid: " + strings.Join(files, ", ")}
}

// cacheChecks flags stale caches: a present cache file silently
// overrides later source/.env edits in dev — the classic "my change does
// nothing" trap.
func cacheChecks(root string) []Check {
	cacheDir := filepath.Join(root, "bootstrap", "cache")
	checks := []Check{
		cacheCheck("config", filepath.Join(cacheDir, "config.php"), "config:clear"),
		cacheCheck("event", filepath.Join(cacheDir, "events.php"), "event:clear"),
	}

	routes, _ := filepath.Glob(filepath.Join(cacheDir, "routes*.php"))
	if len(routes) == 0 {
		return append(checks, Check{"route_cache", Pass, ""})
	}

	return append(checks, cacheCheck("route", routes[0], "route:clear"))
}

// slowChecks runs the checks that wait on the network or boot PHP
// concurrently; each writes only its own slot, keeping the report order.
func slowChecks(
	ctx context.Context,
	request Request,
	probes probeSet,
) []Check {
	var (
		slow  [slowChecksNumber]Check
		group sync.WaitGroup
	)

	group.Go(func() { slow[0] = probes.database(ctx) })
	group.Go(func() { slow[1] = probes.migrations(ctx) })
	group.Go(func() {
		if !request.Audit {
			slow[2] = Check{checkAudit, Skip, "not asked for"}

			return
		}

		slow[2] = auditCheck(ctx, request.Root)
	})
	group.Go(func() { slow[3] = probes.workers(ctx) })
	group.Wait()

	return slow[:]
}

func (e examiner) workersProbe(proj *laravel.Project, backlog backlogReader) func(context.Context) Check {
	return func(ctx context.Context) Check {
		dir, err := e.apps.RuntimeDir(proj.Root())
		if err != nil {
			return Check{checkWorkers, Fail, err.Error()}
		}

		status, err := rundir.ReadStatus(dir, proj.Root())
		if err != nil {
			return Check{checkWorkers, Fail, err.Error()}
		}

		return queueWorkersCheck(ctx, status, backlog)
	}
}

func databaseCheck(ctx context.Context, proj *laravel.Project) Check {
	dbConn, err := dbconn.OpenPinged(ctx, proj, "")
	if err != nil {
		return Check{checkDatabase, Fail, err.Error()}
	}

	_ = dbConn.Close()

	return Check{checkDatabase, Pass, ""}
}

// migrationsCheck flags pending migrations: the actual DB schema lags what the
// migrations define — the classic "table/column doesn't exist" after pulling a
// branch.
func migrationsCheck(ctx context.Context, proj *laravel.Project) Check {
	out, err := proj.Artisan(ctx, "migrate:status")
	if err != nil {
		return Check{
			checkMigrations, Skip, "could not run migrate:status (needs php + a reachable DB)",
		}
	}

	if pending := countPendingMigrations(out); pending > 0 {
		return Check{
			checkMigrations,
			Warn,
			fmt.Sprintf("%d pending migration(s) — run `php artisan migrate`", pending),
		}
	}

	return Check{checkMigrations, Pass, ""}
}

// countPendingMigrations counts not-yet-run migrations in `migrate:status`
// output, handling both the modern "<name> ... Pending" format and the legacy
// "| No  | <name> |" table.
func countPendingMigrations(out string) int {
	pending := 0

	for line := range strings.SplitSeq(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, "Pending") || strings.HasPrefix(trimmed, "| No ") {
			pending++
		}
	}

	return pending
}

func cacheCheck(label, path, clearCmd string) Check {
	name := label + "_cache"

	info, err := os.Stat(path)
	if err != nil {
		return Check{name, Pass, ""}
	}

	return Check{name, Warn, label + " is cached (" + filepath.Base(path) + ", " +
		info.ModTime().
			Format(cacheTimeLayout) +
		") — source/.env edits ignored until `php artisan " + clearCmd + "`"}
}

// auditCheck runs `composer audit` against composer.lock and summarizes any
// advisories. composer exits non-zero when advisories exist, but still prints
// the JSON on stdout, so the exit code is ignored.
func auditCheck(ctx context.Context, root string) Check {
	_, err := exec.LookPath("composer")
	if err != nil {
		return Check{checkAudit, Skip, "composer not on PATH"}
	}

	_, err = os.Stat(filepath.Join(root, laravel.ComposerLockFile))
	if err != nil {
		return Check{checkAudit, Skip, "no composer.lock"}
	}

	cmd := exec.CommandContext(ctx, "composer", "audit", "--locked", "--format=json", "--no-interaction")
	cmd.Dir = root
	out, _ := cmd.Output()

	names, ok := parseAuditAdvisories(out)
	if !ok {
		return Check{checkAudit, Skip, "could not parse composer audit output"}
	}

	if len(names) == 0 {
		return Check{checkAudit, Pass, "no known vulnerabilities"}
	}

	return Check{
		checkAudit, Warn,
		strconv.Itoa(len(names)) + " vulnerable package(s): " + strings.Join(names, ", "),
	}
}

// parseAuditAdvisories extracts the advisory package names from `composer audit
// --format=json` output. Returns ok=false when the bytes aren't valid audit JSON.
func parseAuditAdvisories(out []byte) ([]string, bool) {
	var res struct {
		Advisories json.RawMessage `json:"advisories"`
	}

	err := json.Unmarshal(out, &res)
	if err != nil || res.Advisories == nil {
		return nil, false
	}

	// PHP encodes an empty array as [], so a clean audit is a list, not a map.
	var byPackage map[string]json.RawMessage

	err = json.Unmarshal(res.Advisories, &byPackage)
	if err != nil {
		var none []json.RawMessage
		if json.Unmarshal(res.Advisories, &none) == nil && len(none) == 0 {
			return []string{}, true
		}

		return nil, false
	}

	return slices.Sorted(maps.Keys(byPackage)), true
}
