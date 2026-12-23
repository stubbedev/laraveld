package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
)

// configFileOf returns the config file a dotted key lives in ("app" for
// "app.name").
func configFileOf(key string) string {
	file, _, _ := strings.Cut(key, ".")

	return file
}

func configValue(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	return projectConfigValue(ctx, proj, argString(args, "key"))
}

// projectConfigValue is the config tool's answer for key in proj.
func projectConfigValue(ctx context.Context, proj *laravel.Project, key string) (toolResult, error) {
	if key == "" {
		return configListing(ctx, proj,
			"Pass a dotted key, e.g. \"app.name\" or \"database.connections\", "+
				"or a file name like \"app\" for the whole file."), nil
	}

	static, err := proj.Config(key)
	if errors.Is(err, fs.ErrNotExist) {
		paths, pathsErr := proj.ConfigLookupPaths(configFileOf(key))
		if pathsErr != nil {
			return toolResult{}, fmt.Errorf("config files for %q: %w", key, pathsErr)
		}

		return configListing(ctx, proj, fmt.Sprintf("config(%q) is not set: %s.", key, missingConfigFiles(paths))), nil
	}

	if err != nil {
		return toolResult{}, fmt.Errorf("read config(%q): %w", key, err)
	}

	resolved, note := resolveLossyConfig(ctx, proj, key, static)
	if !resolved.Found {
		return textResult(fmt.Sprintf("config(%q) is not set.", key)), nil
	}

	res := jsonResult(ctx, redactConfigValue(key, resolved.Value))
	if note != "" {
		res.Content = append(res.Content, contentBlock{Type: contentText, Text: note})
	}

	return res, nil
}

// missingConfigFiles says that none of the files a config lookup consulted
// exists.
func missingConfigFiles(paths laravel.ConfigPaths) string {
	files := paths.Files()
	last := len(files) - 1

	switch last {
	case 0:
		return files[0] + " does not exist"
	case 1:
		return fmt.Sprintf("neither %s nor %s exists", files[0], files[1])
	default:
		return fmt.Sprintf("none of %s or %s exists", strings.Join(files[:last], ", "), files[last])
	}
}

// configListing answers with the app's config files and a note.
func configListing(ctx context.Context, proj *laravel.Project, note string) toolResult {
	files, err := proj.ConfigFiles()
	if err != nil {
		files = []string{} // no config dir: an empty listing still answers the question
	}

	return jsonResult(ctx, map[string]any{"config_files": files, keyNote: note})
}

// resolveLossyConfig re-resolves a key through PHP when its static value
// depends on code only PHP runs, rather than returning a partial answer. When
// PHP can't run, the static value is still the best answer available,
// returned with a note saying so.
func resolveLossyConfig(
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

	paths, pathsErr := proj.ConfigLookupPaths(configFileOf(key))

	return static, fmt.Sprintf(
		"Read statically: part of this value comes from code only PHP runs (a method call, a class constant, …) "+
			"in %s, so it may be incomplete. PHP could not resolve it (%v); "+
			"make sure `php` runs in the app ("+devconfig.PHPEnv+") for the exact value.",
		strings.Join(paths.Files(), ", "),
		errors.Join(phpErr, pathsErr),
	)
}

// redactConfigValue masks secrets (APP_KEY, passwords, API secrets, …) so they
// never reach the client.
func redactConfigValue(key string, val any) any {
	if !isNonEmptyScalar(val) {
		return redactValue(val)
	}

	if sensitiveKeyRe.MatchString(lastSegment(key)) {
		return redacted
	}

	return val
}
