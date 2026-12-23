package inspect

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// configArgs are the arguments of the config tool.
type configArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Key string `json:"key,omitzero" jsonschema:"Dotted config key, or a config file name. Omit to list the config files."`
}

func configValue(ctx context.Context, proj *laravel.Project, args configArgs) (mcptool.Result, error) {
	key := args.Key
	if key == "" {
		return configListing(proj,
			"Pass a dotted key, e.g. \"app.name\" or \"database.connections\", "+
				"or a file name like \"app\" for the whole file."), nil
	}

	static, err := proj.Config(key)
	if errors.Is(err, fs.ErrNotExist) {
		paths, pathsErr := proj.ConfigLookupPaths(workspace.ConfigFileOf(key))
		if pathsErr != nil {
			return mcptool.Result{}, fmt.Errorf("config files for %q: %w", key, pathsErr)
		}

		return configListing(proj, fmt.Sprintf("config(%q) is not set: %s.", key, missingConfigFiles(paths))), nil
	}

	if err != nil {
		return mcptool.Result{}, fmt.Errorf("read config(%q): %w", key, err)
	}

	resolved, note := workspace.ResolveConfig(ctx, proj, key, static)
	if !resolved.Found {
		return mcptool.Text(fmt.Sprintf("config(%q) is not set.", key)), nil
	}

	result := mcptool.Data(resolved.Value)
	if note != "" {
		result = result.WithNote(note)
	}

	return result, nil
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
func configListing(proj *laravel.Project, note string) mcptool.Result {
	files, err := proj.ConfigFiles()
	if err != nil {
		files = []string{} // no config dir: an empty listing still answers the question
	}

	return mcptool.Data(map[string]any{"config_files": files, keyNote: note})
}
