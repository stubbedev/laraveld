package doctor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	// appDebugConfig is the debug entry of Laravel's stock config/app.php.
	appDebugConfig = "<?php\nreturn ['debug' => (bool) env('APP_DEBUG', false)];\n"
	appDebugOff    = workspace.AppDebugKey + "=false"
)

func checkOfEnvironment(t *testing.T, project *laravel.Project) Check {
	t.Helper()

	for _, check := range envChecks(t.Context(), project) {
		if check.Name == checkEnvironment {
			return check
		}
	}

	t.Fatalf("no %s check", checkEnvironment)

	return Check{Name: "", Status: "", Detail: ""}
}

func TestDoctorEnvironmentKeepsAnEmptyAppEnv(t *testing.T) {
	t.Parallel()

	project := laraveltest.Project(t, laraveltest.Files{laravel.DotEnv: "APP_KEY=base64:k\nAPP_ENV=\n"})

	if got := checkOfEnvironment(t, project); got.Status != Pass || got.Detail != "APP_ENV= "+appDebugOff {
		t.Errorf("%s = %+v, want the empty APP_ENV kept and the unset app.debug as false", checkEnvironment, got)
	}
}

func TestDoctorEnvironmentReportsAppDebugAsTheAppReadsIt(t *testing.T) {
	t.Parallel()

	for env, want := range map[string]string{
		"APP_DEBUG=true\n":  workspace.AppDebugKey + "=true",
		"APP_DEBUG=false\n": appDebugOff,
		"APP_DEBUG=0\n":     appDebugOff,
		"":                  appDebugOff,
	} {
		project := laraveltest.Project(t, laraveltest.Files{
			laravel.DotEnv:   "APP_KEY=base64:k\nAPP_ENV=local\n" + env,
			"config/app.php": appDebugConfig,
		})

		if got := checkOfEnvironment(t, project); got.Status != Pass || got.Detail != "APP_ENV=local "+want {
			t.Errorf("%s with %q = %+v, want %q", checkEnvironment, env, got, "APP_ENV=local "+want)
		}
	}
}

func TestDoctorReportsAnEnvFilePhpdotenvRejects(t *testing.T) {
	t.Parallel()

	root := laraveltest.App(t, laraveltest.Files{laravel.DotEnv: "APP_KEY=base64:k\nAPP_NAME=Acme Shop\n"})
	record := filepath.Join(t.TempDir(), "ran")

	checks := doctorChecks(t, root, writeRecordingPHP(t, record), "")

	want := filepath.Join(root, laravel.DotEnv) + ": invalid env file: line 2: unexpected whitespace"
	if got := checks[checkEnvFile]; got.Status != Fail || !strings.Contains(got.Detail, want) {
		t.Errorf("%s: %+v, want an error with %q", checkEnvFile, got, want)
	}

	if got := checks[checkConfigFile]; got.Status != Pass {
		t.Errorf("%s: %+v, want ok", checkConfigFile, got)
	}

	for _, name := range []string{checkDatabase, checkMigrations, checkWorkers} {
		if got := checks[name]; got.Status != Skip || !strings.Contains(got.Detail, checkEnvFile) {
			t.Errorf("%s: %+v, want skipped pointing at %s", name, got, checkEnvFile)
		}
	}

	ran, err := os.ReadFile(record) //nolint:gosec // G304: record is the test's own temp file
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("php ran %q (%v), want no PHP under an invalid %s", ran, err, laravel.DotEnv)
	}
}

func TestDoctorReportsAnEnvExamplePhpdotenvRejects(t *testing.T) {
	t.Parallel()

	project := laraveltest.Project(t, laraveltest.Files{
		laravel.DotEnv:     "APP_KEY=base64:k\n",
		laravel.EnvExample: "APP_KEY=\nAPP_NAME=Acme Shop\n",
	})

	for _, check := range envChecks(t.Context(), project) {
		if check.Name == checkEnvKeys {
			if check.Status != Fail || !strings.Contains(check.Detail, laravel.EnvExample+": invalid env file") {
				t.Errorf("%s = %+v, want the invalid %s", checkEnvKeys, check, laravel.EnvExample)
			}

			return
		}
	}

	t.Errorf("no %s check", checkEnvKeys)
}

func TestDoctorComparesTheSelectedEnvFileWithTheExample(t *testing.T) {
	t.Parallel()

	staging := laravel.SpecificEnvFile("staging")
	root := laraveltest.App(t, laraveltest.Files{
		laravel.DotEnv:     "APP_KEY=base64:k\nAPP_NAME=Acme\n",
		staging:            "APP_KEY=base64:k\n",
		laravel.EnvExample: "APP_KEY=\nAPP_NAME=\n",
	})
	project := laraveltest.New(t, root, laravel.Options{EnvName: "staging", PHP: nil, Cache: nil, ProcessEnv: nil})

	for _, check := range envChecks(t.Context(), project) {
		if check.Name == checkEnvKeys {
			want := "missing from " + staging + ": APP_NAME"
			if check.Status != Warn || !strings.Contains(check.Detail, want) {
				t.Errorf("%s = %+v, want a warning with %q", checkEnvKeys, check, want)
			}

			return
		}
	}

	t.Errorf("no %s check", checkEnvKeys)
}
