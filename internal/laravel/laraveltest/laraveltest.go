// Package laraveltest builds Laravel apps on disk for tests.
package laraveltest

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
)

// VendorDir is the vendor directory of composer's default layout, which
// InstalledPackages installs into.
const VendorDir = "vendor"

const (
	artisanScript     = "<?php\n"
	composerDir       = VendorDir + "/composer/"
	emptyArrayScript  = "<?php\n\nreturn array();\n"
	autoloadRealClass = "<?php\n\nclass ComposerAutoloaderInitLaraveldTest\n{\n}\n"
	providerPrefix    = `LaraveldTest\`
	providerClass     = "ServiceProvider"
	providerSourceDir = "src"
	mergeConfigClass  = `class ServiceProvider extends \Illuminate\Support\ServiceProvider
{
    public function register(): void
    {
        $this->mergeConfigFrom(__DIR__.'/../config/%s.php', '%s');
    }
}
`
)

// packagesDir holds verbatim copies of the config files composer packages
// ship, at <package>/config/<name>.php as an app's own.
const packagesDir = "packages"

//go:embed packages
var packageFiles embed.FS

// Files are an app's files by path relative to its root, slash separated.
type Files map[string]string

// App writes files below a new temporary directory, next to an artisan file
// that makes it a Laravel app root, and returns the root.
func App(t *testing.T, files Files) string {
	t.Helper()

	root := t.TempDir()
	tree := Files{laravel.ArtisanFile: artisanScript}
	maps.Copy(tree, files)
	testfs.WriteTree(t, root, tree)

	return root
}

// Project is the live-environment Project of App(t, files).
func Project(t *testing.T, files Files) *laravel.Project {
	t.Helper()

	return New(t, App(t, files), laravel.Options{EnvName: "", PHP: nil, Cache: nil, ProcessEnv: nil})
}

// New is laravel.New(root, opts), failing the test when it errors.
func New(t *testing.T, root string, opts laravel.Options) *laravel.Project {
	t.Helper()

	project, err := laravel.New(root, opts)
	if err != nil {
		t.Fatal(err)
	}

	return project
}

// FrameworkConfig is PackageConfig of laravel/framework (11+), with the
// framework InstalledPackages alone.
func FrameworkConfig(t *testing.T, names ...string) Files {
	t.Helper()

	files := PackageConfig(t, laravel.FrameworkPackage, names...)
	maps.Copy(files, InstalledPackages(t, Framework()))

	return files
}

// Framework is laravel/framework as a Package: Laravel registers the
// framework's providers itself, so it has none for discovery.
func Framework() Package {
	return Package{Name: laravel.FrameworkPackage, Provider: "", DontDiscover: nil}
}

// PackageConfig is the named config files (without .php) that the composer
// package pkg ships, where an app with pkg installed has them below vendor.
func PackageConfig(t *testing.T, pkg string, names ...string) Files {
	t.Helper()

	files := make(Files, len(names))

	for _, name := range names {
		configFile := path.Join(packagesDir, pkg, filepath.ToSlash(laravel.AppConfigFile(name)))

		src, err := packageFiles.ReadFile(configFile)
		if err != nil {
			t.Fatalf("%s config %s: %v", pkg, name, err)
		}

		files[filepath.ToSlash(laravel.VendorConfigFile(pkg, name))] = string(src)
	}

	return files
}

// Package is a composer package installed in an app, which Laravel discovers
// through the service provider ProviderClass(Name). Provider is that class's
// PHP source after its namespace line, empty for a package with no provider.
// DontDiscover is the package's own extra.laravel.dont-discover.
type Package struct {
	Name         string
	Provider     string
	DontDiscover []string
}

// ProviderClass is the class name of the service provider InstalledPackages
// registers for the composer package pkg.
func ProviderClass(pkg string) string {
	return providerNamespace(pkg) + `\` + providerClass
}

// PackageClass is the file of the class named class in the namespace of the
// composer package pkg's service provider, which InstalledPackages autoloads
// from the package's src directory; body is its PHP source after the
// namespace line.
func PackageClass(pkg, class, body string) Files {
	return Files{
		path.Join(VendorDir, pkg, providerSourceDir, class+laravel.PHPExt): "<?php\n\nnamespace " +
			providerNamespace(pkg) + ";\n\n" + body,
	}
}

func providerNamespace(pkg string) string {
	return providerPrefix + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}

		return '_'
	}, pkg)
}

// Installed is InstalledPackages of the composer packages pkgs, each with a
// service provider that merges the package's config/<name>.php under <name>,
// name being the last segment of the package's name. The config files
// themselves come from PackageConfig or the test.
func Installed(t *testing.T, pkgs ...string) Files {
	t.Helper()

	packages := make([]Package, len(pkgs))
	for i, pkg := range pkgs {
		packages[i] = ConfigMerging(pkg)
	}

	return InstalledPackages(t, packages...)
}

// ConfigMerging is the composer package pkg with a service provider that
// merges the package's config/<name>.php under <name>, name being the last
// segment of pkg.
func ConfigMerging(pkg string) Package {
	return Package{
		Name: pkg, Provider: fmt.Sprintf(mergeConfigClass, path.Base(pkg), path.Base(pkg)), DontDiscover: nil,
	}
}

// InstalledPackages is the composer metadata of an app with pkgs installed:
// composer.json, vendor/composer/installed.json, the generated autoloader
// files and each package's service provider below its src directory.
func InstalledPackages(t *testing.T, pkgs ...Package) Files {
	t.Helper()

	type installedPackage struct {
		Name        string         `json:"name"`
		InstallPath string         `json:"install-path"` //nolint:tagliatelle // composer's own key
		Extra       map[string]any `json:"extra"`
	}

	files := Files{laravel.ComposerManifestFile: "{}"}
	packages := make([]installedPackage, 0, len(pkgs))

	var psr4 strings.Builder

	psr4.WriteString("<?php\n\n$vendorDir = dirname(__DIR__);\n\nreturn array(\n")

	for _, pkg := range pkgs {
		discovery := map[string]any{}
		if len(pkg.DontDiscover) > 0 {
			discovery["dont-discover"] = pkg.DontDiscover
		}

		if pkg.Provider != "" {
			discovery["providers"] = []string{ProviderClass(pkg.Name)}
		}

		packages = append(packages, installedPackage{
			Name: pkg.Name, InstallPath: "../" + pkg.Name, Extra: map[string]any{"laravel": discovery},
		})

		if pkg.Provider == "" {
			continue
		}

		fmt.Fprintf(&psr4, "    '%s\\\\' => array($vendorDir . '/%s/%s'),\n",
			strings.ReplaceAll(providerNamespace(pkg.Name), `\`, `\\`), pkg.Name, providerSourceDir)
		maps.Copy(files, PackageClass(pkg.Name, providerClass, pkg.Provider))
	}

	psr4.WriteString(");\n")

	installed, err := json.Marshal(map[string]any{"packages": packages})
	if err != nil {
		t.Fatal(err)
	}

	files[composerDir+"installed.json"] = string(installed)
	files[composerDir+"autoload_psr4.php"] = psr4.String()
	files[composerDir+"autoload_namespaces.php"] = emptyArrayScript
	files[composerDir+"autoload_classmap.php"] = emptyArrayScript
	files[composerDir+"autoload_files.php"] = emptyArrayScript
	files[composerDir+"autoload_real.php"] = autoloadRealClass

	return files
}
