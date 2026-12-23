package doctor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

const (
	validConfig   = "serve:\n  workers: 3\n"
	invalidConfig = "serve:\n  wrokers: 3\n"
)

func TestConfigFileCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
		status  Status
		detail  string
	}{
		{name: "no file", content: "", status: Pass, detail: "no " + devconfig.FileName},
		{name: "valid", content: validConfig, status: Pass, detail: devconfig.FileName},
		{name: "invalid", content: invalidConfig, status: Fail, detail: "/serve/wrokers"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if testCase.content != "" {
				testfs.Write(t, filepath.Join(dir, devconfig.FileName), testCase.content)
			}

			_, files, err := devconfig.Load(dir, "")

			got := configFileCheck(files, err)
			if got.Name != checkConfigFile || got.Status != testCase.status ||
				!strings.Contains(got.Detail, testCase.detail) {
				t.Errorf("got %+v, want status %s with %q in the detail", got, testCase.status, testCase.detail)
			}
		})
	}
}

func doctorChecks(t *testing.T, root, php, envName string) map[string]Check {
	t.Helper()

	process := workspacetest.Process(t, root, map[string]string{devconfig.PHPEnv: php})

	report, err := Run(t.Context(), process, Request{Root: root, EnvName: envName, Audit: false})
	if err != nil {
		t.Fatal(err)
	}

	checks := map[string]Check{}
	for _, check := range report.Checks {
		checks[check.Name] = check
	}

	return checks
}

func TestDoctorValidatesTheOverlayOfItsEnv(t *testing.T) {
	t.Parallel()

	overlay := "laraveld.testing.yaml"
	root := laraveltest.App(t, laraveltest.Files{
		devconfig.FileName: validConfig,
		overlay:            invalidConfig,
	})

	live := doctorChecks(t, root, testfs.Script(t, "php", "#!/bin/sh\n"), "")
	if got := live[checkConfigFile]; got.Status != Pass {
		t.Errorf("without env: %+v, want ok", got)
	}

	withEnv := doctorChecks(t, root, testfs.Script(t, "php", "#!/bin/sh\n"), "testing")

	got := withEnv[checkConfigFile]
	if want := filepath.Join(root, overlay) + ":2:3: /serve/wrokers"; got.Status != Fail ||
		!strings.Contains(got.Detail, want) {
		t.Errorf("env testing: %+v, want an error with %q", got, want)
	}

	if migrations := withEnv[checkMigrations]; migrations.Status != Skip ||
		!strings.Contains(migrations.Detail, devconfig.FileName) {
		t.Errorf("migrations: %+v, want skipped for the invalid %s", migrations, devconfig.FileName)
	}
}

func writeRecordingPHP(t *testing.T, record string) string {
	t.Helper()

	return testfs.Script(t, "php", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+record+"\n")
}

func TestDoctorRunsNoPHPUnderAnInvalidConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		config string
		valid  bool
	}{
		{name: "valid", config: validConfig, valid: true},
		{name: "invalid", config: invalidConfig, valid: false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			root := laraveltest.App(t, laraveltest.Files{
				devconfig.FileName:    testCase.config,
				laravel.DotEnv:        "DB_CONNECTION=dynamic\n",
				"config/database.php": "<?php\nreturn ['default' => env('DB_CONNECTION'), 'connections' => []];\n",
			})
			record := filepath.Join(t.TempDir(), "ran")
			php := writeRecordingPHP(t, record)

			checks := doctorChecks(t, root, php, "")

			ran, err := os.ReadFile(record) //nolint:gosec // G304: record is the test's own temp file
			if testCase.valid {
				if !strings.Contains(string(ran), "tinker") {
					t.Errorf("php ran %q (%v), want the database check's tinker fallback", ran, err)
				}

				return
			}

			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("php ran %q (%v), want no PHP under an invalid %s", ran, err, devconfig.FileName)
			}

			for _, name := range []string{checkDatabase, checkMigrations, checkWorkers} {
				if got := checks[name]; got.Status != Skip ||
					!strings.Contains(got.Detail, checkConfigFile) {
					t.Errorf("%s: %+v, want skipped pointing at %s", name, got, checkConfigFile)
				}
			}
		})
	}
}
