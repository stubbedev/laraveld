package laravel

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/composer"
	"github.com/stubbedev/phpkit/consteval"
	"github.com/stubbedev/phpkit/hostfs"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/plugins/laravel/discovery"
)

// BootstrapProvidersFile lists the app's own service providers (Laravel 11+),
// relative to the app root.
const BootstrapProvidersFile = "bootstrap/providers.php"

const (
	mergeConfigMethod    = "mergeConfigFrom"
	registerMethod       = "register"
	bootMethod           = "boot"
	installedManifest    = "installed.json"
	composerVendorSubdir = "composer"

	packageToolsProvider  = `Spatie\LaravelPackageTools\PackageServiceProvider`
	packageToolsConfigure = "configurePackage"
	packageToolsName      = "name"
	packageToolsConfig    = "hasConfigFile"
	packageToolsPrefix    = "laravel-"
	packageToolsProviders = "Providers"
	packageToolsConfigDir = "../config"

	configFunction    = "config"
	envFunction       = "env"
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
	autoload  *composer.Autoload
	framework string
	installed []composer.Package
	manifest  string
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

	found := make([][]configMerge, len(providers))
	failed := make([]error, len(providers))

	inParallel(len(providers), func(index int) {
		found[index], failed[index] = p.providerMerges(vendor.autoload, providers[index])
	})

	err = errors.Join(failed...)
	if err != nil {
		return nil, err
	}

	var registered, booted []configMerge

	for _, merges := range found {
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

	layout, err := deriveCached(p.cache, composerManifest, func() (composer.Layout, error) {
		return composer.Locate(composer.OSHost(), p.root)
	})
	if err != nil {
		return nil, false, fmt.Errorf("locate the composer vendor directory of %s: %w", p.root, err)
	}

	manifest := filepath.Join(layout.VendorDir, composerVendorSubdir, installedManifest)
	if !isFile(manifest) {
		return nil, false, nil
	}

	vendor, err := deriveCached(
		p.cache,
		manifest,
		func() (*vendorPackages, error) { return p.loadVendorPackages(manifest) },
	)

	return vendor, err == nil, err
}

func (p *Project) loadVendorPackages(manifest string) (*vendorPackages, error) {
	autoload, err := composer.Load(composer.OSHost(), p.root)
	if err != nil {
		return nil, fmt.Errorf("load the composer autoloader of %s: %w", p.root, err)
	}

	installed, err := composer.Installed(hostfs.OS(), autoload.VendorDir())
	if err != nil {
		return nil, fmt.Errorf("read the installed packages of %s: %w", p.root, err)
	}

	framework, err := p.discovery(autoload, installed).Installation()
	if err != nil && !errors.Is(err, discovery.ErrNotLaravel) {
		return nil, fmt.Errorf("find laravel/framework among the installed packages of %s: %w", p.root, err)
	}

	return &vendorPackages{autoload: autoload, framework: framework.Dir, installed: installed, manifest: manifest}, nil
}

func (p *Project) discovery(autoload *composer.Autoload, installed []composer.Package) discovery.Project {
	return discovery.Project{FS: hostfs.OS(), Autoload: autoload, Env: p.env.process, Packages: installed}
}

func (p *Project) providerClasses(vendor *vendorPackages) ([]string, error) {
	manifest := discovery.PackagesCachePath(p.root, p.env.process)
	if !isFile(manifest) {
		manifest = vendor.manifest
	}

	providers, err := deriveCached(p.cache, manifest, p.discovery(vendor.autoload, vendor.installed).Providers)
	if err != nil {
		return nil, fmt.Errorf("list the package providers of %s: %w", p.root, err)
	}

	if !isFile(p.Path(BootstrapProvidersFile)) {
		return providers, nil
	}

	app, err := p.runFile(p.Path(BootstrapProvidersFile))
	if err != nil {
		return nil, err
	}

	return slices.Concat(providers, texts(app)), nil
}

func texts(value consteval.Value) []string {
	out := make([]string, 0, value.Items().Len())

	for _, item := range value.Items().All() {
		if text, isText := item.Value.Text(); isText {
			out = append(out, text)
		}
	}

	return out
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

		registered, err := p.staticCallWrites(autoload, scan.registerCalls)
		if err != nil {
			return nil, err
		}

		booted, err := p.staticCallWrites(autoload, scan.otherCalls)
		if err != nil {
			return nil, err
		}

		return slices.Concat(scan.merges, registered, atBoot(booted)), nil
	}

	return nil, nil
}

func atBoot(writes []configMerge) []configMerge {
	booted := slices.Clone(writes)
	for i := range booted {
		booted[i].boot = true
	}

	return booted
}

type providerScan struct {
	merges        []configMerge
	registerCalls []staticCall
	otherCalls    []staticCall
}

func (p *Project) compileProvider(path string, src []byte) (*providerScan, error) {
	scan := &providerScan{merges: nil, registerCalls: nil, otherCalls: nil}

	err := parsePHP(path, src, func(file *phpfile.File) error {
		reader := p.providerReader(file, path)

		ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
			class, isClass := ast.As[ast.ClassDecl](node)
			if isClass {
				reader.class(scan, class)
			}

			return !isClass
		})

		return nil
	})

	return scan, err
}

type providerReader struct {
	file *phpfile.File
	path string
	eval consteval.Options
}

func (p *Project) providerReader(file *phpfile.File, path string) providerReader {
	eval := p.noEnv()
	eval.File = consteval.StringValue(path)

	return providerReader{file: file, path: path, eval: eval}
}

func withoutEnv(eval consteval.Options) consteval.Options {
	eval.Functions = maps.Clone(eval.Functions)
	delete(eval.Functions, consteval.FunctionKey(envFunction))

	return eval
}

func (r providerReader) evaluator() consteval.Evaluator {
	return consteval.New(r.file.Src, r.file.Names, r.eval)
}

func (r providerReader) class(scan *providerScan, class ast.ClassDecl) {
	declared, _ := r.declaredClass(class)
	packageTools := strings.EqualFold(declared.parent, packageToolsProvider)

	for _, member := range class.Members().All() {
		method, isMethod := ast.As[ast.Method](member)
		if !isMethod || method.Body().IsNil() {
			continue
		}

		name := method.Name().Span().Text(r.file.Src)
		scan.merges = append(scan.merges, r.methodMerges(method, name)...)

		if strings.EqualFold(name, registerMethod) {
			scan.registerCalls = append(scan.registerCalls, r.foreignStaticCalls(method)...)
		} else {
			scan.otherCalls = append(scan.otherCalls, r.foreignStaticCalls(method)...)
		}

		if packageTools && strings.EqualFold(name, packageToolsConfigure) {
			scan.merges = append(scan.merges, r.packageToolsConfigs(method)...)
		}
	}
}

func (r providerReader) evaluatorAt(method ast.Method, offset uint32) consteval.Evaluator {
	eval := r.evaluator()

	for _, stmt := range method.Body().Stmts().All() {
		if stmt.Span().Start >= offset {
			break
		}

		if expr, isExpr := ast.As[ast.ExprStmt](stmt); isExpr && expr.Expr().Kind() == ast.KindAssign {
			eval.Eval(expr.Expr())
		}
	}

	return eval
}

func plainArgs(list ast.ArgList) ([]ast.Expr, bool) {
	args := make([]ast.Expr, 0, list.Args().Len())

	for _, arg := range list.Args().All() {
		if !arg.Name().IsNil() || arg.Unpack() || arg.Placeholder() {
			return nil, false
		}

		args = append(args, arg.Value())
	}

	return args, !list.RestPlaceholder()
}

// methodMerges are the merges and the writes of a provider's method in the order
// they stand in it. A write outside register counts as made at boot: it leaves
// its key unknown, but does not hide what a package merges beside it.
func (r providerReader) methodMerges(method ast.Method, name string) []configMerge {
	var merges []configMerge

	booted := strings.EqualFold(name, bootMethod)
	registers := strings.EqualFold(name, registerMethod)

	ast.Walk(method.Body().Node(), func(node ast.Node) bool {
		if merge, isMerge := r.mergeCall(method, node); isMerge {
			merge.boot = booted
			merges = append(merges, merge)
		}

		for _, write := range r.nodeWrites(node) {
			write.boot = !registers
			merges = append(merges, write)
		}

		return true
	})

	return merges
}

func (r providerReader) mergeCall(method ast.Method, node ast.Node) (configMerge, bool) {
	none := configMerge{key: "", path: "", boot: false, optional: false}

	call, isCall := ast.As[ast.MethodCall](node)
	if !isCall || !r.file.IsThis(call.Object()) || !r.file.Is(call.Name(), mergeConfigMethod) {
		return none, false
	}

	args, plain := plainArgs(call.Args())
	if !plain || len(args) != 2 {
		return none, false
	}

	eval := r.evaluatorAt(method, call.Span().Start)
	path, key := eval.Eval(args[0]), eval.Eval(args[1])

	keyText, isKey := key.Text()
	if !isKey {
		return none, false
	}

	pathText, isPath := path.Text()
	if isPath && filepath.IsAbs(pathText) {
		pathText = filepath.Clean(pathText)
	} else {
		pathText = ""
	}

	return configMerge{key: keyText, path: pathText, boot: false, optional: false}, true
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
	eval := r.evaluator()

	for _, call := range calls {
		args, plain := plainArgs(call.Args())

		switch {
		case !plain:
		case r.file.Is(call.Name(), packageToolsName) && len(args) == 1:
			if name, isText := eval.Eval(args[0]).Text(); isText {
				pkg.name = name
			}
		case r.file.Is(call.Name(), packageToolsConfig):
			pkg.configs = pkg.configFileNames(args, &eval)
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

func (pkg packageToolsPackage) configFileNames(args []ast.Expr, eval *consteval.Evaluator) []string {
	if len(args) == 0 {
		return []string{pkg.shortName()}
	}

	value := eval.Eval(args[0])
	if value.Kind() == consteval.Null {
		return []string{pkg.shortName()}
	}

	if name, isText := value.Text(); isText {
		return []string{name}
	}

	return texts(value)
}

func (r providerReader) configWrites(within ast.Node) []configMerge {
	var writes []configMerge

	ast.Walk(within, func(node ast.Node) bool {
		writes = append(writes, r.nodeWrites(node)...)

		return true
	})

	return writes
}

func (r providerReader) nodeWrites(node ast.Node) []configMerge {
	keys := r.writtenConfigKeys(node)
	if len(keys) == 0 {
		return nil
	}

	writes := make([]configMerge, 0, len(keys))
	eval := r.evaluator()

	for _, key := range keys {
		if text, isText := eval.Eval(key).Text(); isText {
			writes = append(writes, configMerge{key: text, path: "", boot: false, optional: false})
		}
	}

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
