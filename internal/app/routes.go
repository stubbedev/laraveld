package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel"
)

func routes(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	all, err := routeList(ctx, proj)
	if err != nil {
		return toolResult{}, err
	}

	all = filterRoutes(all, args)

	// Best-effort: resolve each controller action to a clickable file:line so the
	// caller can jump straight to the handler. Closures/unresolvable actions are
	// left untouched.
	psr4 := psr4Map(proj)
	for _, route := range all {
		if loc := resolveActionFile(proj, psr4, fmt.Sprint(route["action"])); loc != "" {
			route["action_file"] = loc
		}
	}

	return jsonResult(ctx, all), nil
}

// routeList is the app's routes as `php artisan route:list --json` lists them.
func routeList(ctx context.Context, proj *laravel.Project) ([]map[string]any, error) {
	out, err := proj.Artisan(ctx, "route:list", "--json")
	if err != nil {
		return nil, fmt.Errorf("list the routes: %w", err)
	}

	var all []map[string]any

	err = json.Unmarshal([]byte(out), &all)
	if err != nil {
		return nil, fmt.Errorf("could not parse route:list output: %w", err)
	}

	return all, nil
}

// filterRoutes keeps the route:list rows matching the path/name/method
// arguments (case-insensitive substring matches). It filters in place.
func filterRoutes(all []map[string]any, args map[string]any) []map[string]any {
	pathF := strings.ToLower(argString(args, keyPath))
	methodF := strings.ToUpper(argString(args, "method"))
	nameF := strings.ToLower(argString(args, "name"))

	if pathF == "" && methodF == "" && nameF == "" {
		return all
	}

	matches := func(route map[string]any, field, want string, fold func(string) string) bool {
		return want == "" || strings.Contains(fold(fmt.Sprint(route[field])), want)
	}

	return slices.DeleteFunc(all, func(route map[string]any) bool {
		return !matches(route, "uri", pathF, strings.ToLower) ||
			!matches(route, "name", nameF, strings.ToLower) ||
			!matches(route, "method", methodF, strings.ToUpper)
	})
}

// psr4Dirs is a PSR-4 target, which composer.json allows as one directory or a
// list of them.
type psr4Dirs []string

func (d *psr4Dirs) UnmarshalJSON(data []byte) error {
	var one string

	err := json.Unmarshal(data, &one)
	if err == nil {
		*d = psr4Dirs{one}

		return nil
	}

	var many []string

	err = json.Unmarshal(data, &many)
	if err != nil {
		return fmt.Errorf("psr-4 target is neither a directory nor a list: %w", err)
	}

	*d = many

	return nil
}

// composerAutoload is one autoload section of composer.json.
type composerAutoload struct {
	PSR4 map[string]psr4Dirs `json:"psr-4"` //nolint:tagliatelle // composer.json key
}

// composerManifest is the slice of composer.json psr4Map reads.
type composerManifest struct {
	Autoload    composerAutoload `json:"autoload"`
	AutoloadDev composerAutoload `json:"autoload-dev"` //nolint:tagliatelle // composer.json key
}

// psr4Map reads composer.json's PSR-4 autoload prefixes (both autoload and
// autoload-dev) into namespace-prefix → relative dirs. Empty on any error.
func psr4Map(p *laravel.Project) map[string]psr4Dirs {
	raw, err := os.ReadFile(p.Path(laravel.ComposerManifestFile))
	if err != nil {
		return nil
	}

	var doc composerManifest
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}

	out := map[string]psr4Dirs{}
	maps.Copy(out, doc.Autoload.PSR4)
	maps.Copy(out, doc.AutoloadDev.PSR4)

	return out
}

// resolveActionFile maps a route action ("App\\Http\\Controllers\\X@method" or
// an invokable "App\\Http\\Controllers\\X") to "relative/path.php:line" using the
// PSR-4 map. Returns "" for closures or anything it can't resolve.
func resolveActionFile(proj *laravel.Project, psr4 map[string]psr4Dirs, action string) string {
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
func longestPSR4Prefix(psr4 map[string]psr4Dirs, class string) string {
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

// errRouteNotFound completes `named route "x" not found`.
var errRouteNotFound = errors.New("not found")

func absoluteURL(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	base := strings.TrimRight(proj.Env(appURLEnv, defaultAppURL), "/")

	if name := argString(args, "route"); name != "" {
		all, rerr := routeList(ctx, proj)
		if rerr != nil {
			return toolResult{}, rerr
		}

		for _, route := range all {
			if fmt.Sprint(route["name"]) == name {
				uri := strings.TrimLeft(fmt.Sprint(route["uri"]), "/")

				return textResult(base + "/" + uri), nil
			}
		}

		return toolResult{}, fmt.Errorf("named route %q %w", name, errRouteNotFound)
	}

	path := strings.TrimLeft(argString(args, keyPath), "/")

	return textResult(base + "/" + path), nil
}
