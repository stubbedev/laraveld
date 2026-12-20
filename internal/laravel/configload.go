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
	cached         *phpArray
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
		cache: "", cached: nil, merge: true, hasConfigDir: false,
		appFiles: nil, composerDir: "", frameworkDir: "", frameworkNames: nil, packages: nil,
	}

	cache, cached := p.cachedConfigFile()
	if !cached {
		return p.loadSourceLayout(layout)
	}

	value, err := p.evalFile(cache)
	if err != nil {
		return nil, err
	}

	arr, isArr := value.(*phpArray)
	if !isArr {
		return nil, fmt.Errorf("%s %w", cache, errConfigNotAnArray)
	}

	layout.cache, layout.cached = cache, arr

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
		path := p.cachePath(env, ConfigCacheEnv, ConfigCacheFile)
		if isFile(path) {
			return path, true
		}
	}

	return "", false
}

func (p *Project) cachePath(env environment, key, file string) string {
	value, set := lookupEnv(env, key)
	if !set || value == nil {
		return p.Path(file)
	}

	path := PHPString(value)
	if path != "" && strings.ContainsRune(absoluteCachePrefixes, rune(path[0])) {
		return path
	}

	return PHPString(joinPaths(p.root, path))
}

func (p *Project) script(path string) (*phpScript, error) {
	return loadCached(p.cache, path, func(src []byte) (*phpScript, error) { return compileScript(path, src) })
}

func (p *Project) evalFile(path string) (any, error) {
	script, err := p.script(path)
	if err != nil {
		return nil, err
	}

	value, returned := script.run(newScope(p.root, &p.env))
	if !returned {
		return nil, fmt.Errorf("%s %w", path, errConfigNoReturn)
	}

	return value, nil
}

func (p *Project) resolveConfigName(name string) (any, error) {
	layout, err := p.configLayout()
	if err != nil {
		return nil, err
	}

	if layout.cached != nil {
		value, found := layout.cached.lookup(stringKey(name))
		if !found {
			return nil, fmt.Errorf("config %q in %s: %w", name, layout.cache, fs.ErrNotExist)
		}

		return value, nil
	}

	value, found, err := p.loadConfiguration(layout, name)
	if err != nil {
		return nil, err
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
			return nil, err
		}

		found = true
	}

	if !found {
		return nil, fmt.Errorf("read config %q: %w", name, fs.ErrNotExist)
	}

	return value, nil
}

func (p *Project) mergeConfigFrom(value any, path []string, merge configMerge) (any, error) {
	if merge.path == "" {
		return arraySet(value, path, unresolved{}), nil
	}

	pkg, err := p.evalFile(merge.path)
	if err != nil {
		return nil, err
	}

	current, found := arrayGet(value, path)
	if !found {
		current = newList()
	}

	pkgArr, pkgIsArr := pkg.(*phpArray)
	currentArr, currentIsArr := current.(*phpArray)

	if !pkgIsArr || !currentIsArr {
		return arraySet(value, path, unresolved{}), nil
	}

	return arraySet(value, path, pkgArr.merged(currentArr)), nil
}

func (p *Project) loadConfiguration(layout *configLayout, name string) (any, bool, error) {
	var base any

	hasBase := layout.merge && slices.Contains(layout.frameworkNames, name)
	if hasBase {
		var err error

		base, err = p.evalFile(layout.frameworkConfigFile(name))
		if err != nil {
			return nil, false, err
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

		return p.setNestedConfig(name, nil, false, files)
	}

	app, err := p.evalFile(p.Path(files[0].path))
	if err != nil {
		return nil, false, err
	}

	if hasBase {
		app = mergeFrameworkConfig(name, base, app)
	}

	return p.setNestedConfig(name, app, true, files[1:])
}

func (p *Project) setNestedConfig(name string, value any, found bool, files []configFile) (any, bool, error) {
	for _, file := range files {
		nested, err := p.evalFile(p.Path(file.path))
		if err != nil {
			return nil, false, err
		}

		value = arraySet(value, strings.Split(strings.TrimPrefix(file.key, name+configKeySep), configKeySep), nested)
		found = true
	}

	return value, found, nil
}

func arraySet(target any, path []string, value any) any {
	if len(path) == 0 {
		return value
	}

	arr, isArr := target.(*phpArray)
	if !isArr {
		arr = newList()
	}

	child, _ := arr.lookup(stringKey(path[0]))

	return arr.with(stringKey(path[0]), arraySet(child, path[1:], value))
}

func arrayGet(target any, path []string) (any, bool) {
	for _, seg := range path {
		arr, isArr := target.(*phpArray)
		if !isArr {
			return nil, false
		}

		var found bool

		target, found = arr.lookup(stringKey(seg))
		if !found || target == nil {
			return nil, false
		}
	}

	return target, target != nil
}

func mergeFrameworkConfig(name string, base, app any) any {
	baseArr, baseIsArr := base.(*phpArray)
	appArr, appIsArr := app.(*phpArray)

	if !baseIsArr || !appIsArr {
		return unresolved{}
	}

	merged := baseArr.merged(appArr)

	for _, option := range frameworkMergedOptions(name) {
		over, set := merged.lookup(stringKey(option))

		switch {
		case !set && !isResolved(over):
			return unresolved{}
		case !set || over == nil:
		default:
			baseOption, _ := baseArr.lookup(stringKey(option))
			merged = merged.with(stringKey(option), mergedOption(baseOption, over))
		}
	}

	return merged
}

func mergedOption(base, over any) any {
	baseArr, baseIsArr := base.(*phpArray)
	overArr, overIsArr := over.(*phpArray)

	if !baseIsArr || !overIsArr {
		return unresolved{}
	}

	return baseArr.merged(overArr)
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
