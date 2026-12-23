package laravel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/stubbedev/phpkit/consteval"

	"github.com/stubbedev/laraveld/internal/charset"
	"github.com/stubbedev/laraveld/internal/truncate"
)

// isConfigKey reports whether key is safe to write into PHP code as it is.
func isConfigKey(key string) bool {
	return charset.Only(key, func(char rune) bool { return charset.Word(char) || strings.ContainsRune(".*-", char) })
}

// PHPExt is the extension of PHP source files.
const PHPExt = ".php"

const (
	laravelAppDir     = "app"
	laravelConfigDir  = "config"
	laravelStorageDir = "storage"
	laravelDBDir      = "database"
	laravelVendorDir  = "vendor"
)

// VendorConfigFile is the config file name that the composer package pkg
// ships, relative to the app root when composer installs it into the default
// vendor directory.
func VendorConfigFile(pkg, name string) string {
	return filepath.Join(laravelVendorDir, pkg, laravelConfigDir, name+PHPExt)
}

// AppConfigFile is the app's own config file name, relative to its root.
func AppConfigFile(name string) string {
	return filepath.Join(laravelConfigDir, name+PHPExt)
}

func frameworkMergedOptions(name string) []string {
	switch name {
	case "auth":
		return []string{"guards", "providers", "passwords"}
	case "broadcasting", "database", "queue":
		return []string{"connections"}
	case "cache":
		return []string{"stores"}
	case "filesystems":
		return []string{"disks"}
	case "logging":
		return []string{"channels"}
	case "mail":
		return []string{"mailers"}
	default:
		return nil
	}
}

var (
	errConfigInvalidKey = errors.New("invalid config key")
	errConfigNonJSON    = errors.New("returned non-JSON")
)

const configPreviewLen = 200

// ConfigValue is a resolved config key.
type ConfigValue struct {
	// Value is the key's value; nil when not Found (or set to null).
	Value any
	// Found reports whether the key is set.
	Found bool
	// Lossy reports that the value, or whether the key is set, depends on
	// code that only running PHP resolves, such as a method call; only
	// ConfigViaPHP gives the faithful answer.
	Lossy bool
}

// ConfigPaths are the files that supply one top-level config name, relative
// to the app root.
type ConfigPaths struct {
	// Cache is the app's cached configuration, bootstrap/cache/config.php
	// unless APP_CONFIG_CACHE moves it. When it exists Laravel reads every
	// name from it and no other file.
	Cache string
	// App is the app's config/<name>.php.
	App string
	// Framework is the installed laravel/framework's config/<name>.php,
	// empty when the app turns off the framework merge or the framework is
	// not installed.
	Framework string
	// Packages are the files service providers merge under the app's with
	// mergeConfigFrom, in the order they merge.
	Packages []string
}

// Files are the paths that are set: the cache alone when there is one, else
// the app's, then those Config merges under it.
func (paths ConfigPaths) Files() []string {
	if paths.Cache != "" {
		return []string{paths.Cache}
	}

	return slices.DeleteFunc(
		slices.Concat([]string{paths.App, paths.Framework}, paths.Packages),
		func(file string) bool {
			return file == ""
		},
	)
}

// ConfigLookupPaths are the files Config consults for the config file name:
// the cached configuration when the app has one, else the app's, the
// framework's unless bootstrap/app.php turns that merge off, and those the
// installed packages' service providers merge with mergeConfigFrom.
func (p *Project) ConfigLookupPaths(name string) (ConfigPaths, error) {
	layout, err := p.configLayout()
	if err != nil {
		return ConfigPaths{}, err
	}

	return layout.paths(p.root, name), nil
}

// ConfigSources are the files of ConfigLookupPaths(name) that exist, in
// lookup order, relative to the app root.
func (p *Project) ConfigSources(name string) ([]string, error) {
	paths, err := p.ConfigLookupPaths(name)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(paths.Files(), func(rel string) bool { return !isFile(p.Path(rel)) }), nil
}

// Config statically resolves a dotted config key (name.path.into.array): the
// first segment is the top-level config name, the rest navigate its value.
// An error wrapping fs.ErrNotExist means no file supplies the name.
func (p *Project) Config(key string) (ConfigValue, error) {
	segs := strings.Split(key, configKeySep)

	value, err := p.configName(segs[0])
	if err != nil {
		return notFoundConfig(false), err
	}

	for _, seg := range segs[1:] {
		if value.Kind() != consteval.Array {
			return notFoundConfig(value.Kind() == consteval.Unknown), nil
		}

		var found bool

		value, found = lookup(value, seg)
		if !found {
			return notFoundConfig(value.Kind() == consteval.Unknown), nil
		}
	}

	if value.Kind() == consteval.Unknown {
		return notFoundConfig(true), nil
	}

	exported, lossy := export(value)

	return ConfigValue{Value: exported, Found: true, Lossy: lossy}, nil
}

func notFoundConfig(lossy bool) ConfigValue {
	return ConfigValue{Value: nil, Found: false, Lossy: lossy}
}

// LookupConfigString returns a scalar config value cast to a string as PHP
// casts it (PHPString), and whether it is set: false when the key is
// missing, an array or unreadable. An empty string is set, and so are null
// and false, which cast empty, since config($key, $default) returns them
// rather than its default.
func (p *Project) LookupConfigString(key string) (string, bool) {
	value, err := p.Config(key)
	if err != nil || !value.Found {
		return "", false
	}

	switch value.Value.(type) {
	case map[string]any, []any:
		return "", false
	default:
		return PHPString(value.Value), true
	}
}

// ConfigStringOr is LookupConfigString's value, or def when it is not set, as
// config($key, $default) resolves it: an empty string and null are kept.
func (p *Project) ConfigStringOr(key, def string) string {
	if value, found := p.LookupConfigString(key); found {
		return value
	}

	return def
}

// ConfigMap returns a config value that is an array with string keys, or nil.
func (p *Project) ConfigMap(key string) map[string]any {
	value, err := p.Config(key)
	if err != nil || !value.Found {
		return nil
	}

	obj, isMap := value.Value.(map[string]any)
	if !isMap {
		return nil
	}

	return obj
}

// ConfigFiles lists the config names Config resolves, sorted: the cached
// configuration's when the app has one, else the app's config/**/*.php
// keyed as LoadConfiguration keys them (config/services/foo.php is
// services.foo), the framework's merged under them unless bootstrap/app.php
// turns that merge off, and those installed packages merge with
// mergeConfigFrom. An error wrapping fs.ErrNotExist means the app has no
// config directory and nothing to merge under one.
func (p *Project) ConfigFiles() ([]string, error) {
	layout, err := p.configLayout()
	if err != nil {
		return nil, err
	}

	names := layout.names()
	if len(names) == 0 && layout.cache == "" && !layout.hasConfigDir {
		return nil, fmt.Errorf("list config files of %s: %w", p.root, fs.ErrNotExist)
	}

	return names, nil
}

// ConfigViaPHP resolves a config key by booting the app via artisan and
// returning the merged value as JSON, Found when config()->has it, so a key
// set to null is Found. It is the slow path for keys whose static read is
// Lossy.
func (p *Project) ConfigViaPHP(ctx context.Context, key string) (ConfigValue, error) {
	if !isConfigKey(key) {
		return notFoundConfig(false), fmt.Errorf("%w %q", errConfigInvalidKey, key)
	}

	out, err := p.Artisan(ctx, "tinker",
		"--execute=echo json_encode(['found' => config()->has('"+key+"'), 'value' => config('"+key+"')]);")
	if err != nil {
		return notFoundConfig(false), err
	}

	var reply phpConfigReply

	err = json.Unmarshal([]byte(out), &reply)
	if err != nil {
		return notFoundConfig(false), fmt.Errorf("php config(%q) %w: %s", key, errConfigNonJSON, preview(out))
	}

	return ConfigValue{Value: reply.Value, Found: reply.Found, Lossy: false}, nil
}

type phpConfigReply struct {
	Found bool `json:"found"`
	Value any  `json:"value"`
}

func preview(s string) string {
	if len(s) <= configPreviewLen {
		return s
	}

	return truncate.UTF8(s, configPreviewLen) + "…"
}

const configKeySep = "."

// Settings of the entries of a config array (a database or queue connection,
// a cache store, a log channel, the failed-job store, a Horizon supervisor).
const (
	// PrefixKey is the setting of a cache store or a database connection that
	// sets the prefix of its keys or of its tables.
	PrefixKey = "prefix"
	// DriverKey is the setting that names the driver an entry uses.
	DriverKey = "driver"
	// ConnectionKey is the setting that names the database, Redis or queue
	// connection an entry uses.
	ConnectionKey = "connection"
	// TableKey is the setting that names the database table an entry stores
	// its rows in.
	TableKey = "table"
	// QueueKey is the setting that names the queue a queue connection pushes
	// to by default, or the queues a Horizon supervisor works.
	QueueKey = "queue"
	// HostKey and PortKey are the settings of a database, Redis or queue
	// connection that name the host and port of its server.
	HostKey = "host"
	PortKey = "port"
)

type configMemo struct {
	layoutOnce sync.Once
	layout     *configLayout
	layoutErr  error

	mu     sync.Mutex
	values map[string]configResult
}

type configResult struct {
	value consteval.Value
	err   error
}

func newConfigMemo() *configMemo {
	return &configMemo{
		layoutOnce: sync.Once{}, layout: nil, layoutErr: nil,
		mu: sync.Mutex{}, values: map[string]configResult{},
	}
}

func (p *Project) configLayout() (*configLayout, error) {
	p.config.layoutOnce.Do(func() {
		p.config.layout, p.config.layoutErr = p.loadConfigLayout()
	})

	return p.config.layout, p.config.layoutErr
}

func (p *Project) configName(name string) (consteval.Value, error) {
	p.config.mu.Lock()
	result, done := p.config.values[name]
	p.config.mu.Unlock()

	if done {
		return result.value, result.err
	}

	value, err := p.resolveConfigName(name)

	p.config.mu.Lock()
	p.config.values[name] = configResult{value: value, err: err}
	p.config.mu.Unlock()

	return value, err
}

func (layout *configLayout) names() []string {
	if layout.cache != "" {
		items := layout.cached.Items()
		names := make([]string, 0, items.Len())

		for _, item := range items.All() {
			if name, known := item.Key.StringCast(); known {
				names = append(names, name)
			}
		}

		slices.Sort(names)

		return slices.Compact(names)
	}

	names := make([]string, 0, len(layout.appFiles)+len(layout.frameworkNames)+len(layout.packages))
	for _, file := range layout.appFiles {
		names = append(names, file.key)
	}

	if layout.merge {
		names = append(names, layout.frameworkNames...)
	}

	for _, merge := range layout.packages {
		top, _, _ := strings.Cut(merge.key, configKeySep)
		names = append(names, top)
	}

	slices.Sort(names)

	return slices.Compact(names)
}

func (layout *configLayout) paths(root, name string) ConfigPaths {
	if layout.cache != "" {
		return ConfigPaths{Cache: relativeTo(root, layout.cache), App: "", Framework: "", Packages: nil}
	}

	paths := ConfigPaths{Cache: "", App: AppConfigFile(name), Framework: "", Packages: nil}
	if layout.frameworkDir != "" {
		paths.Framework = relativeTo(layout.composerDir, layout.frameworkConfigFile(name))
	}

	for _, merge := range layout.packages {
		if top, _, _ := strings.Cut(merge.key, configKeySep); top == name && merge.path != "" {
			paths.Packages = append(paths.Packages, relativeTo(layout.composerDir, merge.path))
		}
	}

	return paths
}

func relativeTo(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}

	return rel
}
