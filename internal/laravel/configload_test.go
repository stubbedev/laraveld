package laravel_test

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/phpkit/plugins/laravel/discovery"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

const (
	appConfigName     = "app"
	cachedName        = "Cached"
	widgetsConfigName = "widgets"
	cachedConfig      = `<?php return ['app' => ['name' => '` + cachedName + `'], 'cache' => ['default' => 'redis']];`
	sourceAppConfig   = `<?php return ['name' => env('APP_NAME', 'Source')];`
	acmePackage       = "acme/widgets"
	toolsPackage      = "spatie/laravel-tools"
)

func TestConfigReadsTheCachedConfigInsteadOfTheSources(t *testing.T) {
	t.Parallel()

	proj := skeleton(t, laraveltest.Files{
		discovery.ConfigCache:                cachedConfig,
		laravel.AppConfigFile(appConfigName): sourceAppConfig,
		laravel.AppConfigFile("extra"):       `<?php return ['only' => 'in the sources'];`,
		laravel.DotEnv:                       "APP_NAME=FromEnv\n",
	})

	wantConfig(t, proj, map[string]any{"app.name": cachedName, "cache.default": redisConnection})

	got, err := proj.Config("extra.only")
	if err == nil || got.Found {
		t.Errorf("extra.only = %#v, %v; want missing, the cached config replaces every source", got.Value, err)
	}

	files, err := proj.ConfigFiles()
	if err != nil || !slices.Equal(files, []string{appConfigName, "cache"}) {
		t.Errorf("ConfigFiles() = %v, %v; want the cached names [app cache]", files, err)
	}

	paths, err := proj.ConfigLookupPaths(appConfigName)
	if err != nil || !slices.Equal(paths.Files(), []string{discovery.ConfigCache}) {
		t.Errorf("ConfigLookupPaths(app).Files() = %v, %v; want [%s]", paths.Files(), err, discovery.ConfigCache)
	}
}

func TestConfigFindsTheCachedConfigWhereAppConfigCacheSays(t *testing.T) {
	t.Parallel()

	const relocated = "storage/config.php"

	cases := []struct {
		name    string
		dotEnv  string
		process map[string]string
		want    string
	}{
		{
			name: "process environment", dotEnv: "",
			process: map[string]string{discovery.ConfigCacheVariable: relocated}, want: cachedName,
		},
		{name: ".env", dotEnv: discovery.ConfigCacheVariable + "=" + relocated + "\n", process: nil, want: cachedName},
		{
			name: "elsewhere", dotEnv: discovery.ConfigCacheVariable + "=storage/missing.php\n",
			process: nil, want: "Source",
		},
	}

	for _, test := range cases {
		root := laraveltest.App(t, laraveltest.Files{
			relocated:                            cachedConfig,
			laravel.AppConfigFile(appConfigName): sourceAppConfig,
			laravel.DotEnv:                       test.dotEnv,
		})
		proj := laraveltest.New(t, root, laravel.Options{
			EnvName: "", PHP: nil, Cache: nil,
			ProcessEnv: func(key string) (string, bool) {
				value, set := test.process[key]

				return value, set
			},
		})

		got, err := proj.Config("app.name")
		if err != nil || got.Value != test.want {
			t.Errorf("%s: app.name = %#v, %v; want %s", test.name, got.Value, err, test.want)
		}
	}
}

func discoveryApp(t *testing.T, files laraveltest.Files) *laravel.Project {
	t.Helper()

	tree := laraveltest.Installed(t, acmePackage, laravel.HorizonPackage)
	tree[laravel.VendorConfigFile(acmePackage, widgetsConfigName)] = `<?php return ['size' => 3];`
	tree[laravel.AppConfigFile(appConfigName)] = sourceAppConfig
	maps.Copy(tree, laraveltest.PackageConfig(t, laravel.HorizonPackage, horizonConfigName))
	maps.Copy(tree, files)

	return laraveltest.Project(t, tree)
}

func TestConfigFollowsLaravelsPackageDiscovery(t *testing.T) {
	t.Parallel()

	packagesManifest := `<?php return ['` + acmePackage + `' => ['providers' => ['` +
		laraveltest.ProviderClass(acmePackage) + `']]];`

	cases := []struct {
		name  string
		files laraveltest.Files
		want  []string
	}{
		{
			name:  "every installed package",
			files: nil,
			want:  []string{appConfigName, horizonConfigName, widgetsConfigName},
		},
		{
			name: "dont-discover in composer.json",
			files: laraveltest.Files{
				laravel.ComposerManifestFile: `{"extra": {"laravel": {"dont-discover": ["` + acmePackage + `"]}}}`,
			},
			want: []string{appConfigName, horizonConfigName},
		},
		{
			name:  "dont-discover everything",
			files: laraveltest.Files{laravel.ComposerManifestFile: `{"extra": {"laravel": {"dont-discover": ["*"]}}}`},
			want:  []string{appConfigName},
		},
		{
			name:  "the cached package manifest",
			files: laraveltest.Files{discovery.PackagesCache: packagesManifest},
			want:  []string{appConfigName, widgetsConfigName},
		},
		{
			name: "an app provider",
			files: laraveltest.Files{
				laravel.ComposerManifestFile:   `{"extra": {"laravel": {"dont-discover": ["*"]}}}`,
				laravel.BootstrapProvidersFile: `<?php return [` + laraveltest.ProviderClass(acmePackage) + `::class];`,
			},
			want: []string{appConfigName, widgetsConfigName},
		},
	}

	for _, test := range cases {
		files, err := discoveryApp(t, test.files).ConfigFiles()
		if err != nil || !slices.Equal(files, test.want) {
			t.Errorf("%s: ConfigFiles() = %v, %v; want %v", test.name, files, err, test.want)
		}
	}
}

func TestConfigDiscoversEveryPackageWhenOnlyAPackageDoesNotDiscoverAny(t *testing.T) {
	t.Parallel()

	tree := laraveltest.InstalledPackages(t,
		laraveltest.ConfigMerging(acmePackage),
		laraveltest.Package{Name: "acme/quiet", Provider: "", DontDiscover: []string{"*"}},
	)
	tree[laravel.VendorConfigFile(acmePackage, widgetsConfigName)] = `<?php return ['size' => 3];`

	files, err := laraveltest.Project(t, tree).ConfigFiles()
	if want := []string{widgetsConfigName}; err != nil || !slices.Equal(files, want) {
		t.Errorf("ConfigFiles() = %v, %v; want %v, only the root composer.json ignores every package", files, err, want)
	}
}

func packageToolsProvider(configure string) string {
	return `use Spatie\LaravelPackageTools\Package;
use Spatie\LaravelPackageTools\PackageServiceProvider;

class ServiceProvider extends PackageServiceProvider
{
    public function configurePackage(Package $package): void
    {
        ` + configure + `
    }
}
`
}

func TestConfigReadsPackageToolsConfigFiles(t *testing.T) {
	t.Parallel()

	tree := laraveltest.InstalledPackages(t,
		laraveltest.Package{
			Name: toolsPackage,
			Provider: packageToolsProvider(
				`$package->hasConfigFile('ignored')->name('laravel-tools'); $package->hasConfigFile();`,
			),
			DontDiscover: nil,
		},
		laraveltest.Package{
			Name: acmePackage,
			Provider: packageToolsProvider(
				`$package->name('acme')->hasConfigFile(['acme', 'acme/extra', 'absent']);`,
			),
			DontDiscover: nil,
		},
	)
	tree[laravel.VendorConfigFile(toolsPackage, "tools")] = `<?php return ['enabled' => true];`
	tree[laravel.VendorConfigFile(toolsPackage, "ignored")] = `<?php return ['read' => true];`
	tree[laravel.VendorConfigFile(acmePackage, "acme")] = `<?php return ['size' => 1];`
	tree[laravel.VendorConfigFile(acmePackage, "acme/extra")] = `<?php return ['depth' => 2];`

	proj := laraveltest.Project(t, tree)
	wantConfig(t, proj, map[string]any{"tools.enabled": true, "acme.size": int64(1), "acme.extra.depth": int64(2)})

	files, err := proj.ConfigFiles()
	if err != nil || !slices.Equal(files, []string{"acme", "tools"}) {
		t.Errorf("ConfigFiles() = %v, %v; want [acme tools]: the last hasConfigFile wins and absent has no file",
			files, err)
	}
}

func TestConfigAProviderWritesIsUnknownBelowTheWrittenKey(t *testing.T) {
	t.Parallel()

	tree := laraveltest.InstalledPackages(t, laraveltest.Package{
		Name: acmePackage,
		Provider: `class ServiceProvider extends \Illuminate\Support\ServiceProvider
{
    public function boot(): void
    {
        config(['auth.guards.acme' => ['driver' => 'acme']]);
    }
}
`,
		DontDiscover: nil,
	})
	tree[laravel.AppConfigFile("auth")] = `<?php return ['guards' => ['web' => ['driver' => 'session']]];`

	proj := laraveltest.Project(t, tree)
	wantConfig(t, proj, map[string]any{"auth.guards.web": map[string]any{laravel.DriverKey: "session"}})

	for _, key := range []string{"auth", "auth.guards", "auth.guards.acme"} {
		got, err := proj.Config(key)
		if err != nil || !got.Lossy {
			t.Errorf("%s lossy=%v err=%v; want lossy, a provider writes auth.guards.acme", key, got.Lossy, err)
		}
	}

	if got, _ := proj.Config("auth.guards"); !reflect.DeepEqual(got.Value, map[string]any{
		"web": map[string]any{laravel.DriverKey: "session"}, "acme": nil,
	}) {
		t.Errorf("auth.guards = %#v; want web as read and acme unknown", got.Value)
	}
}

func TestConfigAProviderWritesHidesOnlyWhatIsMergedAfterwards(t *testing.T) {
	t.Parallel()

	const merge = "$this->mergeConfigFrom(__DIR__.'/../config/acme.php', 'acme');"

	const write = "config(['acme.options.db.explain' => true]);"

	const call = "Defaults::write();"

	cases := []struct {
		name     string
		register string
		boot     string
		found    bool
	}{
		{name: "written at boot", register: merge, boot: write, found: true},
		{name: "written after the merge", register: merge + write, boot: "", found: true},
		{name: "written before the merge", register: write + merge, boot: "", found: false},
		{name: "written by a static call at boot", register: merge, boot: call, found: true},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			tree := laraveltest.InstalledPackages(t, laraveltest.Package{
				Name: acmePackage,
				Provider: "class ServiceProvider extends \\Illuminate\\Support\\ServiceProvider\n{\n" +
					"    public function boot(): void\n    {\n        " + testCase.boot + "\n    }\n\n" +
					"    public function register(): void\n    {\n        " + testCase.register + "\n    }\n}\n",
				DontDiscover: nil,
			})
			maps.Copy(tree, laraveltest.PackageClass(acmePackage, "Defaults",
				"class Defaults\n{\n    public static function write(): void\n    {\n        "+write+"\n    }\n}\n"))
			tree[laravel.VendorConfigFile(acmePackage, "acme")] = `<?php return [
    'options' => ['db' => ['explain' => false, 'limit' => 100]],
];`

			proj := laraveltest.Project(t, tree)

			limit, err := proj.Config("acme.options.db.limit")
			if err != nil || limit.Found != testCase.found || limit.Lossy {
				t.Errorf("limit = %#v found=%v lossy=%v err=%v; want found=%v",
					limit.Value, limit.Found, limit.Lossy, err, testCase.found)
			}

			explain, err := proj.Config("acme.options.db.explain")
			if err != nil || !explain.Lossy {
				t.Errorf("explain = %#v lossy=%v err=%v; want lossy, the provider writes it",
					explain.Value, explain.Lossy, err)
			}
		})
	}
}

func TestConfigAStaticMethodAProviderCallsWritesIsUnknown(t *testing.T) {
	t.Parallel()

	tree := laraveltest.InstalledPackages(t, laraveltest.Package{
		Name: acmePackage,
		Provider: `class ServiceProvider extends \Illuminate\Support\ServiceProvider
{
    public function register(): void
    {
        Connections::use(config('acme.use', 'default'));
    }
}
`,
		DontDiscover: nil,
	})
	maps.Copy(tree, laraveltest.PackageClass(acmePackage, "Connections", `class Connections extends Base
{
    public static function use($connection)
    {
        static::configure(config("database.redis.{$connection}"));
        static::undeclared();
    }
}
`))
	maps.Copy(tree, laraveltest.PackageClass(acmePackage, "Base", `class Base extends Connections
{
    protected static function configure(array $config)
    {
        config(['database.redis.acme' => $config]);
        \Illuminate\Support\Facades\Config::set('acme.prefix', 'acme:');
        self::configure($config);
    }
}
`))
	tree[laravel.AppConfigFile("database")] = `<?php return ['redis' => ['default' => ['host' => 'redis']]];`
	tree[laravel.AppConfigFile("acme")] = `<?php return ['prefix' => 'app:', 'use' => 'default'];`

	proj := laraveltest.Project(t, tree)
	wantConfig(t, proj, map[string]any{"database.redis.default.host": redisConnection, "acme.use": "default"})

	for _, key := range []string{"database.redis.acme", "acme.prefix"} {
		got, err := proj.Config(key)
		if err != nil || !got.Lossy {
			t.Errorf("%s = %#v lossy=%v err=%v; want lossy, Base::configure writes it", key, got.Value, got.Lossy, err)
		}
	}
}

func TestConfigReadsTheFrameworkAndPackagesFromComposersVendorDir(t *testing.T) {
	t.Parallel()

	const vendorDir = "lib/deps"

	installed := laraveltest.PackageConfig(t, laravel.FrameworkPackage, queueConfigName)
	maps.Copy(installed, laraveltest.PackageConfig(t, laravel.HorizonPackage, horizonConfigName))
	maps.Copy(installed, laraveltest.InstalledPackages(t,
		laraveltest.Framework(), laraveltest.ConfigMerging(laravel.HorizonPackage)))

	tree := laraveltest.Files{}
	for name, src := range installed {
		tree[path.Join(vendorDir, strings.TrimPrefix(name, laraveltest.VendorDir+"/"))] = src
	}

	tree[laravel.ComposerManifestFile] = `{"config": {"vendor-dir": "` + vendorDir + `"}}`

	link := filepath.Join(t.TempDir(), "app")

	err := os.Symlink(laraveltest.App(t, tree), link)
	if err != nil {
		t.Fatal(err)
	}

	proj := laraveltest.New(t, link, laravel.Options{EnvName: "", PHP: nil, Cache: nil, ProcessEnv: nil})

	wantConfig(t, proj, map[string]any{queueDefault: databaseQueue, "horizon.path": horizonConfigName})

	want := laravel.ConfigPaths{
		Cache: "", App: laravel.AppConfigFile(horizonConfigName),
		Framework: filepath.Join(vendorDir, laravel.FrameworkPackage, laravel.AppConfigFile(horizonConfigName)),
		Packages:  []string{filepath.Join(vendorDir, laravel.HorizonPackage, laravel.AppConfigFile(horizonConfigName))},
	}

	paths, err := proj.ConfigLookupPaths(horizonConfigName)
	if err != nil || !reflect.DeepEqual(paths, want) {
		t.Errorf("ConfigLookupPaths(horizon) = %+v, %v; want %+v", paths, err, want)
	}
}
