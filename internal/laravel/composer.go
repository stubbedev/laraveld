package laravel

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// ComposerManifestFile is the app's composer manifest, relative to its root.
const ComposerManifestFile = "composer.json"

// ComposerAutoload is one autoload section of composer.json.
type ComposerAutoload struct {
	PSR4 map[string]PSR4Dirs `json:"psr-4"` //nolint:tagliatelle // composer.json key
}

// ComposerManifest is the slice of composer.json this package reads.
type ComposerManifest struct {
	Require     map[string]string `json:"require"`
	RequireDev  map[string]string `json:"require-dev"` //nolint:tagliatelle // composer.json key
	Autoload    ComposerAutoload  `json:"autoload"`
	AutoloadDev ComposerAutoload  `json:"autoload-dev"` //nolint:tagliatelle // composer.json key
}

// PSR4 maps each namespace prefix the app autoloads to its directories.
func (m *ComposerManifest) PSR4() map[string]PSR4Dirs {
	out := map[string]PSR4Dirs{}
	maps.Copy(out, m.Autoload.PSR4)
	maps.Copy(out, m.AutoloadDev.PSR4)

	return out
}

// Requires reports whether the app itself asks for the named package, rather
// than one of its packages.
func (m *ComposerManifest) Requires(name string) bool {
	_, runtime := m.Require[name]
	_, dev := m.RequireDev[name]

	return runtime || dev
}

// ComposerManifest returns the parsed composer.json (cached, read-only).
func (p *Project) ComposerManifest() (*ComposerManifest, error) {
	return loadCached(p.cache, p.Path(ComposerManifestFile), func(raw []byte) (*ComposerManifest, error) {
		var manifest ComposerManifest

		err := json.Unmarshal(raw, &manifest)
		if err != nil {
			return nil, fmt.Errorf("parse composer.json: %w", err)
		}

		return &manifest, nil
	})
}

// PSR4Dirs is a PSR-4 target, which composer.json allows as one directory or a
// list of them.
type PSR4Dirs []string

// UnmarshalJSON reads either form.
func (d *PSR4Dirs) UnmarshalJSON(data []byte) error {
	var one string

	err := json.Unmarshal(data, &one)
	if err == nil {
		*d = PSR4Dirs{one}

		return nil
	}

	var many []string

	err = json.Unmarshal(data, &many)
	if err != nil {
		return fmt.Errorf("psr-4 target is neither a directory nor a list: %w", err)
	}

	*d = many

	return nil
}

// ComposerPackage is one installed package as composer.lock records it.
type ComposerPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ComposerLock is the slice of composer.lock this package reads.
type ComposerLock struct {
	Packages    []ComposerPackage `json:"packages"`
	PackagesDev []ComposerPackage `json:"packages-dev"` //nolint:tagliatelle // composer.lock's own key
}

// All returns the runtime and dev packages as one fresh slice. The lock is
// shared through the file cache, so this never appends into its slices.
func (lock *ComposerLock) All() []ComposerPackage {
	return slices.Concat(lock.Packages, lock.PackagesDev)
}

// ComposerLock returns the parsed composer.lock (cached, read-only).
func (p *Project) ComposerLock() (*ComposerLock, error) {
	return loadCached(p.cache, p.Path(ComposerLockFile), func(raw []byte) (*ComposerLock, error) {
		var lock ComposerLock

		err := json.Unmarshal(raw, &lock)
		if err != nil {
			return nil, fmt.Errorf("parse composer.lock: %w", err)
		}

		return &lock, nil
	})
}
