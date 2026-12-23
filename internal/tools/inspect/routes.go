package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

//nolint:lll // struct tags cannot be wrapped
type routesArgs struct {
	workspace.AppArgs
	mcptool.Rendering
	mcptool.Paging

	Path       string `json:"path,omitzero"       jsonschema:"URI substring; start with / to match from a segment."`
	Method     string `json:"method,omitzero"     jsonschema:"HTTP method, e.g. GET, POST."`
	Name       string `json:"name,omitzero"       jsonschema:"Route name substring."`
	Action     string `json:"action,omitzero"     jsonschema:"Controller or method substring."`
	Middleware bool   `json:"middleware,omitzero" jsonschema:"Also show each route's middleware."`
	Limit      int    `json:"limit,omitzero"      jsonschema:"Most routes to return."                               maximum:"2000" minimum:"1"`
}

// defaultRoutes is how many routes the tool lists unless asked for more.
const defaultRoutes = 100

// route is one row of `route:list --json`, plus where its action is defined.
type route struct {
	Method     string `json:"method"`
	URI        string `json:"uri"`
	Name       string `json:"name"`
	Action     string `json:"action"`
	ActionFile string `json:"action_file"`
	Domain     string `json:"domain"`
}

// guardedRoute is a route with its middleware.
type guardedRoute struct {
	route

	Middleware []string `json:"middleware"`
}

// routeLister lists routes and keeps the list its last first page came from:
// booting the app for each further page takes a second, and could answer with
// other routes than the page before.
type routeLister struct {
	mu   sync.Mutex
	last routeSnapshot
}

// routeSnapshot is every route of the app at root under env.
type routeSnapshot struct {
	root string
	env  string
	rows []guardedRoute
}

// list is every route of proj: for a further page those the first came from,
// if they are still kept.
func (l *routeLister) list(ctx context.Context, proj *laravel.Project, args routesArgs) ([]guardedRoute, error) {
	l.mu.Lock()
	last := l.last
	l.mu.Unlock()

	if args.Cursor != "" && last.root == proj.Root() && last.env == args.Env {
		return last.rows, nil
	}

	rows, err := routeList(ctx, proj)
	if err != nil {
		return nil, err
	}

	l.mu.Lock()
	l.last = routeSnapshot{root: proj.Root(), env: args.Env, rows: rows}
	l.mu.Unlock()

	return rows, nil
}

func (l *routeLister) routes(ctx context.Context, proj *laravel.Project, args routesArgs) (mcptool.Result, error) {
	all, err := l.list(ctx, proj, args)
	if err != nil {
		return mcptool.Result{}, err
	}

	skip, err := mcptool.Resume(args.Paging, uint64(0))
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the list: %w", err)
	}

	var matching []guardedRoute

	for _, row := range all {
		if args.match(row.route) {
			matching = append(matching, row)
		}
	}

	rest := matching[min(skip, uint64(len(matching))):]
	shown := rest[:min(len(rest), args.Limit)]
	locateActions(proj, shown)

	return mcptool.Paged(args.Paging, mcptool.Page[guardedRoute]{
		Rows: shown, More: len(shown) < len(rest),
		After: func(shown uint64) any { return skip + shown },
		Answer: func(rows []guardedRoute) mcptool.Result {
			return mcptool.Data(routesAnswer{Total: len(matching), Routes: args.columns(rows)})
		},
	}), nil
}

type routesAnswer struct {
	Total  int `json:"total"`
	Routes any `json:"routes"`
}

// columns are rows with the columns a asks for.
func (a routesArgs) columns(rows []guardedRoute) any {
	if a.Middleware {
		return rows
	}

	plain := make([]route, len(rows))
	for i, row := range rows {
		plain[i] = row.route
	}

	return plain
}

// routeList is the app's routes as `php artisan route:list --json` lists them.
func routeList(ctx context.Context, proj *laravel.Project) ([]guardedRoute, error) {
	out, err := proj.Artisan(ctx, "route:list", "--json")
	if err != nil {
		return nil, fmt.Errorf("list the routes: %w", err)
	}

	var all []guardedRoute

	err = json.Unmarshal([]byte(out), &all)
	if err != nil {
		return nil, fmt.Errorf("could not parse route:list output: %w", err)
	}

	return all, nil
}

// match reports whether row passes every filter of a. Case does not matter.
func (a routesArgs) match(row route) bool {
	contains := func(value, want string) bool {
		return strings.Contains(strings.ToLower(value), strings.ToLower(want))
	}

	return contains("/"+strings.TrimPrefix(row.URI, "/"), a.Path) && contains(row.Method, a.Method) &&
		contains(row.Name, a.Name) && contains(row.Action, a.Action)
}

// locateActions sets the ActionFile of each row whose controller it finds.
func locateActions(proj *laravel.Project, rows []guardedRoute) {
	manifest, err := proj.ComposerManifest()
	if err != nil {
		return
	}

	psr4 := manifest.PSR4()
	for i := range rows {
		rows[i].ActionFile = resolveActionFile(proj, psr4, rows[i].Action)
	}
}

// resolveActionFile maps a route action ("App\\Http\\Controllers\\X@method" or
// an invokable "App\\Http\\Controllers\\X") to "relative/path.php:line" using the
// PSR-4 map. Returns "" for closures or anything it can't resolve.
func resolveActionFile(proj *laravel.Project, psr4 map[string]laravel.PSR4Dirs, action string) string {
	if action == "" || !strings.Contains(action, "\\") {
		return ""
	}

	class, method := action, "__invoke"
	if c, m, ok := strings.CutLast(action, "@"); ok {
		class, method = c, m
	}

	prefix := longestPSR4Prefix(psr4, class)
	if prefix == "" {
		return ""
	}

	// Within the prefix, the first directory that holds the file wins.
	file := strings.ReplaceAll(class[len(prefix):], "\\", "/") + ".php"
	for _, dir := range psr4[prefix] {
		rel := filepath.Join(dir, file)

		info, err := os.Stat(proj.Path(rel))
		if err != nil || info.IsDir() {
			continue
		}

		if line := scanFuncLine(proj.Path(rel), method); line > 0 {
			return rel + ":" + strconv.Itoa(line)
		}

		return rel
	}

	return ""
}

// longestPSR4Prefix returns the longest PSR-4 prefix class falls under (e.g.
// App\Http\ over App\), or "" when none does.
func longestPSR4Prefix(psr4 map[string]laravel.PSR4Dirs, class string) string {
	var best string

	for prefix := range psr4 {
		if strings.HasPrefix(class, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}

	return best
}

// scanFuncLine returns the 1-based line of `function <name>(` in a file, or 0.
func scanFuncLine(path, name string) int {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the user's own project source is the point
	if err != nil {
		return 0
	}

	needle := "function " + name + "("

	i := 0
	for line := range strings.Lines(string(raw)) {
		i++
		if strings.Contains(line, needle) {
			return i
		}
	}

	return 0
}

// The app URL variable, and the URL Laravel's stock config/app.php gives the
// app when it is unset.
const (
	appURLEnv     = "APP_URL"
	defaultAppURL = "http://localhost"
)

// errRouteNotFound completes `named route "x" not found`.
var errRouteNotFound = errors.New("not found")

type absoluteURLArgs struct {
	workspace.AppArgs

	Path  string `json:"path,omitzero"  jsonschema:"Path to make absolute, e.g. login."`
	Route string `json:"route,omitzero" jsonschema:"Name of a route to resolve instead of path."`
}

func absoluteURL(ctx context.Context, proj *laravel.Project, args absoluteURLArgs) (mcptool.Result, error) {
	base := strings.TrimRight(proj.Env(appURLEnv, defaultAppURL), "/")

	if name := args.Route; name != "" {
		all, rerr := routeList(ctx, proj)
		if rerr != nil {
			return mcptool.Result{}, rerr
		}

		for _, row := range all {
			if row.Name == name {
				return mcptool.Text(base + "/" + strings.TrimLeft(row.URI, "/")), nil
			}
		}

		return mcptool.Result{}, fmt.Errorf("named route %q %w", name, errRouteNotFound)
	}

	path := strings.TrimLeft(args.Path, "/")

	return mcptool.Text(base + "/" + path), nil
}
