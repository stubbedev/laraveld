package inspect

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

type appInfoArgs struct {
	workspace.AppArgs
	mcptool.Rendering
}

func appInfo(ctx context.Context, proj *laravel.Project, _ appInfoArgs) (mcptool.Result, error) {
	debug, note, err := workspace.AppDebug(ctx, proj)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("find out whether the app debugs: %w", err)
	}

	type pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}

	info := struct {
		Root           string `json:"root"`
		PHPVersion     string `json:"php_version,omitempty"`
		LaravelVersion string `json:"laravel_version,omitempty"`
		AppName        string `json:"app_name,omitempty"`
		AppEnv         string `json:"app_env,omitempty"`
		AppDebug       bool   `json:"app_debug"`
		Note           string `json:"note,omitempty"`
		Telescope      bool   `json:"telescope_installed"`
		Packages       []pkg  `json:"packages"`
	}{
		Root:           proj.Root(),
		PHPVersion:     proj.PHPVersion(ctx),
		LaravelVersion: "", // from composer.lock below
		AppName:        proj.EnvOr("APP_NAME", ""),
		AppEnv:         proj.EnvOr("APP_ENV", ""),
		AppDebug:       debug,
		Note:           note,
		Telescope:      proj.HasPackage(laravel.TelescopePackage),
		Packages:       nil,
	}

	lock, lockErr := proj.ComposerLock()
	if lockErr == nil {
		for _, lockPkg := range lock.All() {
			if lockPkg.Name == laravel.FrameworkPackage {
				info.LaravelVersion = lockPkg.Version
			}

			info.Packages = append(info.Packages, pkg(lockPkg))
		}

		slices.SortFunc(info.Packages, func(a, b pkg) int { return cmp.Compare(a.Name, b.Name) })
	}

	return mcptool.Data(info), nil
}
