package inspect

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/mcptool/mcptooltest"
	"github.com/stubbedev/laraveld/internal/workspace"
)

func missingConfigNote(t *testing.T, proj *laravel.Project, key string) string {
	t.Helper()

	res, err := configValue(
		t.Context(), proj, configArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Key: key},
	)
	if err != nil {
		t.Fatal(err)
	}

	text := mcptooltest.Text(t, res, mcptool.JSON)

	var out map[string]any

	err = json.Unmarshal([]byte(text), &out)
	if err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}

	note, isString := out[keyNote].(string)
	if !isString {
		t.Fatalf("no %s in %s", keyNote, text)
	}

	return note
}

const missingConfigName = "missing"

func TestConfigValueOfAMissingFileNamesTheAppAndFrameworkPaths(t *testing.T) {
	t.Parallel()

	note := missingConfigNote(t, laraveltest.Project(t, laraveltest.FrameworkConfig(t)), missingConfigName+".key")

	for _, path := range []string{
		laravel.AppConfigFile(missingConfigName), laravel.VendorConfigFile(laravel.FrameworkPackage, missingConfigName),
	} {
		if !strings.Contains(note, path) {
			t.Errorf("note = %q, want it to name %s", note, path)
		}
	}
}

func TestConfigValueOfAMissingPackageConfigNamesThePackagePath(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.InstalledPackages(t,
		laraveltest.Framework(), laraveltest.ConfigMerging(laravel.HorizonPackage)))
	note := missingConfigNote(t, proj, "horizon.defaults")

	for _, path := range []string{
		laravel.AppConfigFile("horizon"), laravel.VendorConfigFile(laravel.FrameworkPackage, "horizon"),
		laravel.VendorConfigFile(laravel.HorizonPackage, "horizon"),
	} {
		if !strings.Contains(note, path) {
			t.Errorf("note = %q, want it to name %s", note, path)
		}
	}
}

func TestConfigValueOfAMissingFileWithoutFrameworkMergeNamesOnlyTheAppPath(t *testing.T) {
	t.Parallel()

	files := laraveltest.FrameworkConfig(t)
	files[laravel.BootstrapAppFile] = `<?php return Application::configure(basePath: dirname(__DIR__))
    ->create()
    ->dontMergeFrameworkConfiguration();`
	proj := laraveltest.Project(t, files)

	note := missingConfigNote(t, proj, missingConfigName+".key")

	appFile := laravel.AppConfigFile(missingConfigName)
	if !strings.Contains(note, appFile) {
		t.Errorf("note = %q, want it to name %s", note, appFile)
	}

	frameworkFile := laravel.VendorConfigFile(laravel.FrameworkPackage, missingConfigName)
	if strings.Contains(note, frameworkFile) {
		t.Errorf("note = %q names %s, which an app without the framework merge never reads", note, frameworkFile)
	}
}
