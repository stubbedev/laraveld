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

	Transitive bool `json:"transitive,omitzero" jsonschema:"Also list the packages only other packages require."`
}

func appInfo(ctx context.Context, proj *laravel.Project, args appInfoArgs) (mcptool.Result, error) {
	debug, note, err := workspace.AppDebug(ctx, proj)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("find out whether the app debugs: %w", err)
	}

	info := struct {
		Root           string                    `json:"root"`
		PHPVersion     string                    `json:"php_version,omitempty"`
		LaravelVersion string                    `json:"laravel_version,omitempty"`
		AppName        string                    `json:"app_name,omitempty"`
		AppEnv         string                    `json:"app_env,omitempty"`
		AppDebug       bool                      `json:"app_debug"`
		Note           string                    `json:"note,omitempty"`
		Telescope      bool                      `json:"telescope_installed"`
		Installed      int                       `json:"packages_installed"`
		Packages       []laravel.ComposerPackage `json:"packages"`
	}{
		Root:           proj.Root(),
		PHPVersion:     proj.PHPVersion(ctx),
		LaravelVersion: "", // from composer.lock below
		AppName:        proj.EnvOr("APP_NAME", ""),
		AppEnv:         proj.EnvOr("APP_ENV", ""),
		AppDebug:       debug,
		Note:           note,
		Telescope:      proj.HasPackage(laravel.TelescopePackage),
		Installed:      0,
		Packages:       nil,
	}

	lock, lockErr := proj.ComposerLock()
	if lockErr == nil {
		installed := lock.All()
		info.Installed = len(installed)
		info.LaravelVersion = versionOf(installed, laravel.FrameworkPackage)

		info.Packages, err = listedPackages(proj, installed, args)
		if err != nil {
			return mcptool.Result{}, err
		}
	}

	return mcptool.Data(info), nil
}

// versionOf is the version of the named package among installed, or "".
func versionOf(installed []laravel.ComposerPackage, name string) string {
	for _, pkg := range installed {
		if pkg.Name == name {
			return pkg.Version
		}
	}

	return ""
}

// listedPackages are those of installed that args ask for, by name.
func listedPackages(
	proj *laravel.Project, installed []laravel.ComposerPackage, args appInfoArgs,
) ([]laravel.ComposerPackage, error) {
	if !args.Transitive {
		manifest, err := proj.ComposerManifest()
		if err != nil {
			return nil, fmt.Errorf("find the packages the app requires: %w", err)
		}

		installed = slices.DeleteFunc(installed, func(pkg laravel.ComposerPackage) bool {
			return !manifest.Requires(pkg.Name)
		})
	}

	slices.SortFunc(installed, func(a, b laravel.ComposerPackage) int { return cmp.Compare(a.Name, b.Name) })

	return installed, nil
}
