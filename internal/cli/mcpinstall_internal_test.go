package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/mcpjson"
	"github.com/stubbedev/laraveld/internal/testfs"
)

func installWith(t *testing.T, root string, env map[string]string, args ...string) runResult {
	t.Helper()

	return runWith(t, testHost(t, false, env, new(fakeServer).serve),
		append([]string{"-C", root, mcpName, installName}, args...)...)
}

func readMCPFile(t *testing.T, root string) string {
	t.Helper()

	content, err := os.ReadFile(filepath.Join(root, mcpjson.FileName)) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}

	return string(content)
}

func TestMCPInstallWritesHowItWasStarted(t *testing.T) {
	t.Parallel()

	root := laraveltest.App(t, nil)
	global := filepath.Join(t.TempDir(), "bin")

	inApp := filepath.Join(root, "vendor", "bin")

	for title, test := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"on the PATH":     {nil, []string{"laraveld", mcpName}},
		"Composer":        {map[string]string{envComposerBinDir: inApp}, []string{"vendor/bin/laraveld", mcpName}},
		"global Composer": {map[string]string{envComposerBinDir: global}, []string{global + "/laraveld", mcpName}},
		"npx": {
			map[string]string{envNPMCommand: npmExec},
			[]string{"npx", "-y", "@stubbedev/laraveld@latest", mcpName},
		},
	} {
		got := installWith(t, root, test.env, jsonArg)

		var result mcpInstallResult

		err := json.Unmarshal([]byte(got.stdout), &result)
		if err != nil || got.exit != exitOK || !result.Changed {
			t.Fatalf("%s: exit = %d, %+v, %v, stderr = %s", title, got.exit, result, err, got.stderr)
		}

		if !slices.Equal(append([]string{result.Command}, result.Args...), test.want) {
			t.Errorf("%s: %+v, want %q", title, result, test.want)
		}

		if !strings.Contains(readMCPFile(t, root), `"command": "`+test.want[0]+`"`) {
			t.Errorf("%s: %s", title, readMCPFile(t, root))
		}
	}
}

func TestMCPInstallTwiceChangesNothing(t *testing.T) {
	t.Parallel()

	root := laraveltest.App(t, nil)
	first := installWith(t, root, nil)
	content := readMCPFile(t, root)
	second := installWith(t, root, nil)

	if first.exit != exitOK || !strings.Contains(first.stdout, "now starts laraveld mcp") {
		t.Errorf("first: %+v", first)
	}

	if second.exit != exitOK || !strings.Contains(second.stdout, "already starts laraveld mcp") {
		t.Errorf("second: %+v", second)
	}

	if readMCPFile(t, root) != content {
		t.Error("the second run rewrote the file")
	}
}

func TestMCPInstallKeepsALinkAndPermissions(t *testing.T) {
	t.Parallel()

	root := laraveltest.App(t, nil)
	target := filepath.Join(t.TempDir(), "shared.json")
	testfs.Write(t, target, "{}")

	err := os.Symlink(target, filepath.Join(root, mcpjson.FileName))
	if err != nil {
		t.Fatal(err)
	}

	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	if got := installWith(t, root, nil); got.exit != exitOK {
		t.Fatalf("exit = %d, stderr = %s", got.exit, got.stderr)
	}

	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	link, err := os.Readlink(filepath.Join(root, mcpjson.FileName))
	if err != nil || link != target || after.Mode() != before.Mode() || after.Size() == before.Size() {
		t.Errorf("link %q, %v; mode %s, was %s; %d bytes", link, err, after.Mode(), before.Mode(), after.Size())
	}
}

func TestMCPInstallLeavesAFileItCannotRead(t *testing.T) {
	t.Parallel()

	const broken = `{"mcpServers": {`

	root := laraveltest.App(t, map[string]string{mcpjson.FileName: broken})

	got := installWith(t, root, nil)
	if got.exit != exitFailure || !strings.Contains(got.stderr, mcpjson.FileName) {
		t.Errorf("exit = %d, stderr = %s", got.exit, got.stderr)
	}

	if readMCPFile(t, root) != broken {
		t.Errorf("the file is now %s", readMCPFile(t, root))
	}
}
