package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
)

// AppDebugKey is the config key of the app's debug mode.
const AppDebugKey = "app.debug"

// AppDebug is config('app.debug') as Laravel tests it, by its PHP
// truthiness, so false when it is unset, as config() then returns null. note
// is ResolveConfig's when the value could only be read statically.
func AppDebug(ctx context.Context, proj *laravel.Project) (bool, string, error) {
	static, err := proj.Config(AppDebugKey)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", nil
	}

	if err != nil {
		return false, "", fmt.Errorf("read config(%q): %w", AppDebugKey, err)
	}

	resolved, note := ResolveConfig(ctx, proj, AppDebugKey, static)

	return laravel.PHPTruthy(resolved.Value), note, nil
}

// ConfigFileOf returns the config file a dotted key lives in ("app" for
// "app.name").
func ConfigFileOf(key string) string {
	file, _, _ := strings.Cut(key, ".")

	return file
}

// ResolveConfig re-resolves a key through PHP when its static value
// depends on code only PHP runs, rather than returning a partial answer. When
// PHP can't run, the static value is still the best answer available,
// returned with a note saying so.
func ResolveConfig(
	ctx context.Context,
	proj *laravel.Project,
	key string,
	static laravel.ConfigValue,
) (laravel.ConfigValue, string) {
	if !static.Lossy {
		return static, ""
	}

	viaPHP, phpErr := proj.ConfigViaPHP(ctx, key)
	if phpErr == nil {
		return viaPHP, ""
	}

	paths, pathsErr := proj.ConfigLookupPaths(ConfigFileOf(key))

	return static, fmt.Sprintf(
		"Read statically: part of this value comes from code only PHP runs (a method call, a class constant, …) "+
			"in %s, so it may be incomplete. PHP could not resolve it (%v); "+
			"make sure `php` runs in the app ("+devconfig.PHPEnv+") for the exact value.",
		strings.Join(paths.Files(), ", "),
		errors.Join(phpErr, pathsErr),
	)
}
