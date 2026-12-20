package laravel

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/composer"
	"github.com/stubbedev/phpkit/hostfs"
	"github.com/stubbedev/phpkit/phpfile"
)

// PackagesCacheFile is Laravel's cached package manifest, the providers
// package discovery found, relative to the app root.
const PackagesCacheFile = bootstrapCacheDir + "packages.php"

// BootstrapProvidersFile lists the app's own service providers (Laravel 11+),
// relative to the app root.
const BootstrapProvidersFile = "bootstrap/providers.php"

const (
	mergeConfigMethod      = "mergeConfigFrom"
	bootMethod             = "boot"
	packagesCacheEnv       = "APP_PACKAGES_CACHE"
	installedManifest      = "installed.json"
	composerVendorSubdir   = "composer"
	providersKey           = "providers"
	dontDiscoverEverything = "*"

	packageToolsProvider  = `Spatie\LaravelPackageTools\PackageServiceProvider`
	packageToolsConfigure = "configurePackage"
	packageToolsName      = "name"
	packageToolsConfig    = "hasConfigFile"
	packageToolsPrefix    = "laravel-"
	packageToolsProviders = "Providers"
	packageToolsConfigDir = "../config"

	configFunction    = "config"
	configSetMethod   = "set"
	configFacade      = `Illuminate\Support\Facades\Config`
	configFacadeAlias = "Config"
)

type configMerge struct {
	key      string
	path     string
	boot     bool
	optional bool
}

type vendorPackages struct {
	autoload   *composer.Autoload
	framework  string
	discovered []string
}

type laravelDiscovery struct {
	Providers    []string `json:"providers"`
	DontDiscover []string `json:"dont-discover"` //nolint:tagliatelle // composer's own key
}

type laravelExtra struct {
	Laravel laravelDiscovery `json:"laravel"`
}

type packageToolsPackage struct {
	name    string
	configs []string
}

func (p *Project) packageConfigMerges(vendor *vendorPackages) ([]configMerge, error) {
	providers, err := p.providerClasses(vendor)
	if err != nil {
		return nil, err
	}

	var registered, booted []configMerge

	for _, class := range providers {
		merges, err := p.providerMerges(vendor.autoload, class)
		if err != nil {
			return nil, err
		}

		for _, merge := range merges {
			if merge.boot {
				booted = append(booted, merge)
			} else {
				registered = append(registered, merge)
			}
		}
	}

	return slices.DeleteFunc(slices.Concat(registered, booted), func(merge configMerge) bool {
		return merge.optional && !isFile(merge.path)
	}), nil
}

func (p *Project) vendorPackages() (*vendorPackages, bool, error) {
	composerManifest := p.Path(ComposerManifestFile)
	if !isFile(composerManifest) {
		return nil, false, nil
	}

	layout, err := loadCached(p.cache, composerManifest, func([]byte) (composer.Layout, error) {
		return composer.Locate(composer.OSHost(), p.root)
	})
	if err != nil {
		return nil, false, fmt.Errorf("locate the composer vendor directory of %s: %w", p.root, err)
	}

	manifest := filepath.Join(layout.VendorDir, composerVendorSubdir, installedManifest)
	if !isFile(manifest) {
		return nil, false, nil
	}

	vendor, err := loadCached(
		p.cache,
		manifest,
		func([]byte) (*vendorPackages, error) { return p.loadVendorPackages() },
	)

	return vendor, err == nil, err
}

func (p *Project) loadVendorPackages() (*vendorPackages, error) {
	autoload, err := composer.Load(composer.OSHost(), p.root)
	if err != nil {
		return nil, fmt.Errorf("load the composer autoloader of %s: %w", p.root, err)
	}

	installed, err := composer.Installed(hostfs.OS(), autoload.VendorDir())
	if err != nil {
		return nil, fmt.Errorf("read the installed packages of %s: %w", p.root, err)
	}

	discovered, err := discoveredProviders(autoload.Extra(), installed)
	if err != nil {
		return nil, err
	}

	return &vendorPackages{autoload: autoload, framework: frameworkDir(installed), discovered: discovered}, nil
}

func frameworkDir(installed []composer.Package) string {
	i := slices.IndexFunc(installed, func(pkg composer.Package) bool { return pkg.Name == FrameworkPackage })
	if i < 0 {
		return ""
	}

	return installed[i].Dir
}

func discoveredProviders(rootExtra json.RawMessage, installed []composer.Package) ([]string, error) {
	root, err := parseLaravelExtra(rootExtra)
	if err != nil {
		return nil, fmt.Errorf("%s extra: %w", ComposerManifestFile, err)
	}

	ignored := slices.Clone(root.Laravel.DontDiscover)
	extras := make([]laravelExtra, len(installed))

	for index, pkg := range installed {
		extras[index], err = parseLaravelExtra(pkg.Extra)
		if err != nil {
			return nil, fmt.Errorf("extra of %s: %w", pkg.Name, err)
		}

		ignored = append(ignored, extras[index].Laravel.DontDiscover...)
	}

	if slices.Contains(ignored, dontDiscoverEverything) {
		return nil, nil
	}

	var providers []string

	for i, pkg := range installed {
		if !slices.Contains(ignored, pkg.Name) {
			providers = append(providers, extras[i].Laravel.Providers...)
		}
	}

	return providers, nil
}

func parseLaravelExtra(raw json.RawMessage) (laravelExtra, error) {
	var extra laravelExtra
	if len(raw) == 0 || string(raw) == "[]" {
		return extra, nil
	}

	err := json.Unmarshal(raw, &extra)
	if err != nil {
		return extra, fmt.Errorf("decode the laravel discovery settings: %w", err)
	}

	return extra, nil
}

func (p *Project) providerClasses(vendor *vendorPackages) ([]string, error) {
	processOnly := environment{process: p.env.process, files: nil}

	providers := vendor.discovered

	if manifest := p.cachePath(processOnly, packagesCacheEnv, PackagesCacheFile); isFile(manifest) {
		cached, err := p.evalFile(manifest)
		if err != nil {
			return nil, err
		}

		providers = manifestProviders(cached)
	}

	if isFile(p.Path(BootstrapProvidersFile)) {
		app, err := p.evalFile(p.Path(BootstrapProvidersFile))
		if err != nil {
			return nil, err
		}

		providers = slices.Concat(providers, stringValues(app))
	}

	return providers, nil
}

func manifestProviders(manifest any) []string {
	packages, isArr := manifest.(*phpArray)
	if !isArr {
		return nil
	}

	var providers []string

	for _, pkg := range packages.entries {
		settings, isArr := pkg.value.(*phpArray)
		if !isArr {
			continue
		}

		list, _ := settings.lookup(stringKey(providersKey))
		providers = append(providers, stringValues(list)...)
	}

	return providers
}

func (p *Project) providerMerges(autoload *composer.Autoload, class string) ([]configMerge, error) {
	for candidate := range autoload.Candidates(class) {
		scan, err := loadCached(p.cache, candidate, func(src []byte) (*providerScan, error) {
			return p.compileProvider(candidate, src)
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, err
		}

		writes, err := p.staticCallWrites(autoload, scan.calls)
		if err != nil {
			return nil, err
		}

		return slices.Concat(scan.merges, writes), nil
	}

	return nil, nil
}

type providerScan struct {
	merges []configMerge
	calls  []staticCall
}

func (p *Project) compileProvider(path string, src []byte) (*providerScan, error) {
	scan := &providerScan{merges: nil, calls: nil}

	err := parsePHP(path, src, func(file *phpfile.File) error {
		reader := providerReader{project: p, file: file, path: path}

		ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
			class, isClass := ast.As[ast.ClassDecl](node)
			if isClass {
				scan.merges = append(scan.merges, reader.class(class)...)
				scan.calls = append(scan.calls, reader.foreignStaticCalls(class)...)
			}

			return !isClass
		})

		return nil
	})

	return scan, err
}

type providerReader struct {
	project *Project
	file    *phpfile.File
	path    string
}

func (r providerReader) class(class ast.ClassDecl) []configMerge {
	declared, _ := r.declaredClass(class)
	packageTools := strings.EqualFold(declared.parent, packageToolsProvider)

	merges := r.configWrites(class.Node())

	for _, member := range class.Members().All() {
		method, isMethod := ast.As[ast.Method](member)
		if !isMethod || method.Body().IsNil() {
			continue
		}

		name := method.Name().Span().Text(r.file.Src)
		merges = append(merges, r.mergeCalls(method, strings.EqualFold(name, bootMethod))...)

		if packageTools && strings.EqualFold(name, packageToolsConfigure) {
			merges = append(merges, r.packageToolsConfigs(method)...)
		}
	}

	return merges
}

func (r providerReader) compiler() compiler { return compiler{file: r.file, path: r.path} }

func (r providerReader) scopeAt(method ast.Method, offset uint32) *evalScope {
	scope := newScope(r.project.root, nil)

	for _, stmt := range method.Body().Stmts().All() {
		if stmt.Span().Start >= offset {
			break
		}

		if expr, isExpr := ast.As[ast.ExprStmt](stmt); isExpr && expr.Expr().Kind() == ast.KindAssign {
			r.compiler().expr(expr.Expr()).eval(scope)
		}
	}

	return scope
}

func (r providerReader) mergeCalls(method ast.Method, boot bool) []configMerge {
	var merges []configMerge

	ast.Walk(method.Body().Node(), func(node ast.Node) bool {
		call, isCall := ast.As[ast.MethodCall](node)
		if !isCall || !r.file.IsThis(call.Object()) || !r.file.Is(call.Name(), mergeConfigMethod) {
			return true
		}

		args, plain := r.compiler().args(call.Args())
		if !plain || len(args) != 2 {
			return true
		}

		scope := r.scopeAt(method, call.Span().Start)
		path, key := args[0].eval(scope), args[1].eval(scope)

		keyText, isKey := key.(string)
		if !isKey {
			return true
		}

		pathText, isPath := path.(string)
		if isPath && filepath.IsAbs(pathText) {
			pathText = filepath.Clean(pathText)
		} else {
			pathText = ""
		}

		merges = append(merges, configMerge{key: keyText, path: pathText, boot: boot, optional: false})

		return true
	})

	return merges
}

func (r providerReader) packageToolsConfigs(method ast.Method) []configMerge {
	pkg := r.packageToolsPackage(method)

	base := filepath.Dir(r.path)
	if filepath.Base(base) == packageToolsProviders {
		base = filepath.Dir(base)
	}

	merges := make([]configMerge, 0, len(pkg.configs))

	for _, name := range pkg.configs {
		merges = append(merges, configMerge{
			key:      strings.NewReplacer("/", configKeySep, `\`, configKeySep).Replace(name),
			path:     filepath.Join(base, packageToolsConfigDir, strings.ReplaceAll(name, `\`, "/")+PHPExt),
			boot:     false,
			optional: true,
		})
	}

	return merges
}

func (r providerReader) packageToolsPackage(method ast.Method) packageToolsPackage {
	var calls []ast.MethodCall

	ast.Walk(method.Body().Node(), func(node ast.Node) bool {
		if call, isCall := ast.As[ast.MethodCall](node); isCall {
			calls = append(calls, call)
		}

		return true
	})

	slices.SortStableFunc(calls, func(left, right ast.MethodCall) int {
		return cmp.Compare(left.Span().End, right.Span().End)
	})

	pkg := packageToolsPackage{name: "", configs: nil}
	scope := newScope(r.project.root, nil)

	for _, call := range calls {
		args, plain := r.compiler().args(call.Args())

		switch {
		case !plain:
		case r.file.Is(call.Name(), packageToolsName) && len(args) == 1:
			if name, isText := args[0].eval(scope).(string); isText {
				pkg.name = name
			}
		case r.file.Is(call.Name(), packageToolsConfig):
			pkg.configs = pkg.configFileNames(args, scope)
		default:
		}
	}

	return pkg
}

func (pkg packageToolsPackage) shortName() string {
	_, after, found := strings.Cut(pkg.name, packageToolsPrefix)
	if found {
		return after
	}

	return pkg.name
}

func (pkg packageToolsPackage) configFileNames(args []phpExpr, scope *evalScope) []string {
	if len(args) == 0 {
		return []string{pkg.shortName()}
	}

	switch value := args[0].eval(scope).(type) {
	case nil:
		return []string{pkg.shortName()}
	case string:
		return []string{value}
	default:
		return stringValues(value)
	}
}

func (r providerReader) configWrites(within ast.Node) []configMerge {
	var writes []configMerge

	scope := newScope(r.project.root, nil)

	ast.Walk(within, func(node ast.Node) bool {
		for _, key := range r.writtenConfigKeys(node) {
			if text, isText := r.compiler().expr(key).eval(scope).(string); isText {
				writes = append(writes, configMerge{key: text, path: "", boot: false, optional: false})
			}
		}

		return true
	})

	return writes
}

func (r providerReader) writtenConfigKeys(node ast.Node) []ast.Expr {
	args := ast.ArgsOf(node).Args()
	if args.Len() == 0 {
		return nil
	}

	first := args.At(0).Value()

	if call, isCall := ast.As[ast.Call](node); isCall {
		return r.configArrayKeys(call, first)
	}

	if r.isConfigSet(node) {
		return []ast.Expr{first}
	}

	return nil
}

func (r providerReader) configArrayKeys(call ast.Call, first ast.Expr) []ast.Expr {
	fetch, named := ast.As[ast.ConstFetch](call.Callee())
	array, isArray := ast.As[ast.Array](first)

	if !named || !isArray || r.file.Function(fetch) != configFunction {
		return nil
	}

	keys := make([]ast.Expr, 0, array.Items().Len())
	for _, item := range array.Items().All() {
		keys = append(keys, item.Key())
	}

	return keys
}

func (r providerReader) isConfigSet(node ast.Node) bool {
	if call, isMethod := ast.As[ast.MethodCall](node); isMethod {
		return r.file.Is(call.Name(), configSetMethod) &&
			strings.Contains(strings.ToLower(call.Object().Span().Text(r.file.Src)), configFunction)
	}

	call, isStatic := ast.As[ast.StaticCall](node)
	if !isStatic || !r.file.Is(call.Name(), configSetMethod) {
		return false
	}

	class := r.file.ClassName(call.Class())

	return strings.EqualFold(class, configFacade) || strings.EqualFold(class, configFacadeAlias)
}
