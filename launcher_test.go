package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	launcherPath = "bin/laraveld"
	manifestPath = "package.json"
	locatedPath  = ".binary"
)

// launcher is the Composer package installed in a directory of its own.
type launcher struct {
	root  string
	cache string
}

func installLauncher(t *testing.T) launcher {
	t.Helper()

	_, err := exec.LookPath("php")
	if err != nil {
		t.Skip("needs PHP")
	}

	installed := launcher{root: filepath.Join(t.TempDir(), "a package"), cache: t.TempDir()}

	for _, name := range []string{launcherPath, manifestPath, "src/Binary.php"} {
		content, err := os.ReadFile(name) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}

		writeExecutable(t, filepath.Join(installed.root, name), string(content))
	}

	return installed
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(content), 0o700) //nolint:gosec // executables
	if err != nil {
		t.Fatal(err)
	}
}

// release puts a binary of version that prints its version and arguments in
// the cache, and returns its path.
func (l launcher) release(t *testing.T, version string) string {
	t.Helper()

	path := filepath.Join(l.cache, "laraveld", version, "laraveld_"+runtime.GOOS+"_"+runtime.GOARCH)
	writeExecutable(t, path, "#!/bin/sh\necho "+version+" \"$@\"\n")

	return path
}

// update installs version, as Composer does over an older one.
func (l launcher) update(t *testing.T, version string) {
	t.Helper()

	manifest, err := json.Marshal(map[string]string{"version": version})
	if err != nil {
		t.Fatal(err)
	}

	writeExecutable(t, filepath.Join(l.root, manifestPath), string(manifest))
}

// age makes the manifest older than what the launcher writes next.
func (l launcher) age(t *testing.T) {
	t.Helper()

	old := time.Now().Add(-time.Hour)

	err := os.Chtimes(filepath.Join(l.root, manifestPath), old, old)
	if err != nil {
		t.Fatal(err)
	}
}

func (l launcher) run(t *testing.T, path string) string {
	t.Helper()

	//nolint:gosec // the launcher this test installed
	cmd := exec.CommandContext(t.Context(), filepath.Join(l.root, launcherPath), "status", "a b")
	cmd.Env = []string{"PATH=" + path, "XDG_CACHE_HOME=" + l.cache}

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	return strings.TrimSpace(string(out))
}

func TestLauncherRunsPHPOnlyToLocateTheBinary(t *testing.T) {
	t.Parallel()

	const (
		first  = "1.0.0"
		second = "2.0.0"
		noPHP  = "/nonexistent"
	)

	installed := installLauncher(t)
	installed.release(t, first)
	newer := installed.release(t, second)

	expect := func(when, path, version string) {
		t.Helper()

		if got, want := installed.run(t, path), version+" status a b"; got != want {
			t.Fatalf("%s: printed %q, want %q", when, got, want)
		}
	}

	installed.update(t, first)
	installed.age(t)
	expect("first run", os.Getenv("PATH"), first)
	expect("second run", noPHP, first)

	installed.update(t, second)
	expect("after an update", os.Getenv("PATH"), second)
	installed.age(t)
	expect("again after the update", noPHP, second)

	moved := t.TempDir()

	err := os.Rename(filepath.Join(installed.cache, "laraveld"), filepath.Join(moved, "laraveld"))
	if err != nil {
		t.Fatal(err)
	}

	installed.cache = moved

	expect("after the cache moved", os.Getenv("PATH"), second)

	located, err := os.ReadFile(filepath.Join(installed.root, locatedPath))
	if err != nil || strings.TrimSpace(string(located)) == newer {
		t.Fatalf("still located at %q, %v", located, err)
	}
}
