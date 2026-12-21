package laravel

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/consteval"
	"github.com/stubbedev/phpkit/phpfile"
)

// BootstrapAppFile is the app's bootstrap script, relative to the app root,
// that builds the Application (Laravel 11+).
const BootstrapAppFile = "bootstrap/app.php"

const bootstrapCacheDir = "bootstrap/cache/"

// ConfigCacheFile is where `php artisan config:cache` writes the app's whole
// config, relative to the app root, unless ConfigCacheEnv moves it.
const ConfigCacheFile = bootstrapCacheDir + "config.php"

// ConfigCacheEnv names the variable that moves ConfigCacheFile.
const ConfigCacheEnv = "APP_CONFIG_CACHE"

const (
	dontMergeFrameworkConfigMethod = "dontMergeFrameworkConfiguration"
	absoluteCachePrefixes          = `/\`
)

type configFile struct {
	key  string
	path string
}

type configLayout struct {
	cache          string
	cached         consteval.Value
	merge          bool
	hasConfigDir   bool
	appFiles       []configFile
	composerDir    string
	frameworkDir   string
	frameworkNames []string
	packages       []configMerge
}

func (p *Project) loadConfigLayout() (*configLayout, error) {
	layout := &configLayout{
		cache: "", cached: consteval.Value{}, merge: true, hasConfigDir: false,
		appFiles: nil, composerDir: "", frameworkDir: "", frameworkNames: nil, packages: nil,
	}

	cache, cached := p.cachedConfigFile()
	if !cached {
		return p.loadSourceLayout(layout)
	}

	value, err := p.runFile(cache)
	if err != nil {
		return nil, err
	}

	if value.Kind() != consteval.Array {
		return nil, fmt.Errorf("%s %w", cache, errConfigNotAnArray)
	}

	layout.cache, layout.cached = cache, value

	return layout, nil
}

func (p *Project) loadSourceLayout(layout *configLayout) (*configLayout, error) {
	merge, err := p.mergesFrameworkConfig()
	if err != nil {
		return nil, err
	}

	layout.merge = merge

	layout.appFiles, err = p.appConfigFiles()

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		layout.hasConfigDir = true
	}

	return p.withVendorConfig(layout)
}

func (p *Project) withVendorConfig(layout *configLayout) (*configLayout, error) {
	vendor, installed, err := p.vendorPackages()
	if err != nil {
		return nil, err
	}

	if !installed {
		return layout, nil
	}

	layout.composerDir = vendor.autoload.Dir()

	if layout.merge && vendor.framework != "" {
		layout.frameworkDir = vendor.framework

		layout.frameworkNames, err = frameworkConfigNames(layout.frameworkConfigDir())
		if err != nil {
			return nil, err
		}
	}

	layout.packages, err = p.packageConfigMerges(vendor)
	if err != nil {
		return nil, err
	}

	return layout, nil
}

func (p *Project) cachedConfigFile() (string, bool) {
	processOnly := environment{process: p.env.process, files: nil}

	for _, env := range []environment{processOnly, p.env} {
		path := p.configCachePath(env)
		if isFile(path) {
			return path, true
		}
	}

	return "", false
}

func (p *Project) configCachePath(env environment) string {
	value, set := env.value(ConfigCacheEnv)
	if !set || value.Kind() == consteval.Null {
		return p.Path(ConfigCacheFile)
	}

	path, _ := value.StringCast()
	if path != "" && strings.ContainsRune(absoluteCachePrefixes, rune(path[0])) {
		return path
	}

	return p.Path(path)
}

func (p *Project) resolveConfigName(name string) (consteval.Value, error) {
	layout, err := p.configLayout()
	if err != nil {
		return consteval.UnknownValue(), err
	}

	if layout.cache != "" {
		value, found := lookup(layout.cached, name)
		if !found {
			return consteval.UnknownValue(), fmt.Errorf("config %q in %s: %w", name, layout.cache, fs.ErrNotExist)
		}

		return value, nil
	}

	value, found, err := p.loadConfiguration(layout, name)
	if err != nil {
		return consteval.UnknownValue(), err
	}

	for _, merge := range layout.packages {
		top, rest, nested := strings.Cut(merge.key, configKeySep)
		if top != name {
			continue
		}

		var path []string
		if nested {
			path = strings.Split(rest, configKeySep)
		}

		value, err = p.mergeConfigFrom(value, path, merge)
		if err != nil {
			return consteval.UnknownValue(), err
		}

		found = true
	}

	if !found {
		return consteval.UnknownValue(), fmt.Errorf("read config %q: %w", name, fs.ErrNotExist)
	}

	return value, nil
}

func (p *Project) mergeConfigFrom(value consteval.Value, path []string, merge configMerge) (consteval.Value, error) {
	if merge.path == "" {
		return arraySet(value, path, consteval.UnknownValue()), nil
	}

	pkg, err := p.runFile(merge.path)
	if err != nil {
		return consteval.UnknownValue(), err
	}

	current, found := arrayGet(value, path)
	if !found {
		current = emptyArray()
	}

	return arraySet(value, path, mergedArrays(pkg, current)), nil
}

func (p *Project) loadConfiguration(layout *configLayout, name string) (consteval.Value, bool, error) {
	var base consteval.Value

	hasBase := layout.merge && slices.Contains(layout.frameworkNames, name)
	if hasBase {
		var err error

		base, err = p.runFile(layout.frameworkConfigFile(name))
		if err != nil {
			return consteval.UnknownValue(), false, err
		}
	}

	files := slices.DeleteFunc(slices.Clone(layout.appFiles), func(file configFile) bool {
		top, _, _ := strings.Cut(file.key, configKeySep)

		return top != name
	})

	if len(files) == 0 || files[0].key != name {
		if hasBase {
			return base, true, nil
		}

		return p.setNestedConfig(name, consteval.Value{}, false, files)
	}

	app, err := p.runFile(p.Path(files[0].path))
	if err != nil {
		return consteval.UnknownValue(), false, err
	}

	if hasBase {
		app = mergeFrameworkConfig(name, base, app)
	}

	return p.setNestedConfig(name, app, true, files[1:])
}

func (p *Project) setNestedConfig(
	name string, value consteval.Value, found bool, files []configFile,
) (consteval.Value, bool, error) {
	for _, file := range files {
		nested, err := p.runFile(p.Path(file.path))
		if err != nil {
			return consteval.UnknownValue(), false, err
		}

		value = arraySet(value, strings.Split(strings.TrimPrefix(file.key, name+configKeySep), configKeySep), nested)
		found = true
	}

	return value, found, nil
}

func arraySet(target consteval.Value, path []string, value consteval.Value) consteval.Value {
	if len(path) == 0 {
		return value
	}

	if target.Kind() != consteval.Array {
		target = emptyArray()
	}

	child, _ := lookup(target, path[0])

	return withItem(target, path[0], arraySet(child, path[1:], value))
}

func arrayGet(target consteval.Value, path []string) (consteval.Value, bool) {
	for _, seg := range path {
		if target.Kind() != consteval.Array {
			return target, false
		}

		var found bool

		target, found = lookup(target, seg)
		if !found || target.Kind() == consteval.Null {
			return target, false
		}
	}

	return target, target.Kind() != consteval.Null
}

func mergeFrameworkConfig(name string, base, app consteval.Value) consteval.Value {
	merged := mergedArrays(base, app)
	if merged.Kind() != consteval.Array {
		return merged
	}

	for _, option := range frameworkMergedOptions(name) {
		over, set := lookup(merged, option)

		switch {
		case !set && over.Kind() == consteval.Unknown:
			return consteval.UnknownValue()
		case !set || over.Kind() == consteval.Null:
		default:
			baseOption, _ := lookup(base, option)
			merged = withItem(merged, option, mergedArrays(baseOption, over))
		}
	}

	return merged
}

func (p *Project) appConfigFiles() ([]configFile, error) {
	dir := p.Path(laravelConfigDir)

	var files []configFile

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if path != dir && hiddenConfigEntry(entry) {
			if entry.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if entry.IsDir() || !strings.HasSuffix(entry.Name(), PHPExt) {
			return nil
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return fmt.Errorf("config file %s: %w", path, err)
		}

		key := strings.ReplaceAll(filepath.ToSlash(strings.TrimSuffix(rel, PHPExt)), "/", configKeySep)
		files = append(files, configFile{key: key, path: filepath.Join(laravelConfigDir, rel)})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list config files: %w", err)
	}

	slices.SortStableFunc(files, func(a, b configFile) int { return cmp.Compare(a.key, b.key) })

	return files, nil
}

func (layout *configLayout) frameworkConfigDir() string {
	return filepath.Join(layout.frameworkDir, laravelConfigDir)
}

func (layout *configLayout) frameworkConfigFile(name string) string {
	return filepath.Join(layout.frameworkConfigDir(), name+PHPExt)
}

func frameworkConfigNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list framework config files: %w", err)
	}

	names := make([]string, 0, len(entries))

	for _, entry := range entries {
		name, isPHP := strings.CutSuffix(entry.Name(), PHPExt)
		if isPHP && !entry.IsDir() && !hiddenConfigEntry(entry) {
			names = append(names, name)
		}
	}

	return names, nil
}

func hiddenConfigEntry(entry fs.DirEntry) bool {
	return strings.HasPrefix(entry.Name(), ".")
}

func (p *Project) mergesFrameworkConfig() (bool, error) {
	path := p.Path(BootstrapAppFile)

	dontMerge, err := loadCached(p.cache, path, func(src []byte) (bool, error) {
		found := false

		err := parsePHP(path, src, func(file *phpfile.File) error {
			ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
				call, isCall := ast.As[ast.MethodCall](node)
				found = found || isCall && file.Is(call.Name(), dontMergeFrameworkConfigMethod)

				return !found
			})

			return nil
		})

		return found, err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}

	return !dontMerge, err
}
