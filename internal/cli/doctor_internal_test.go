package cli

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/tools/doctor"
	"github.com/stubbedev/laraveld/internal/workspace"
)

func runDoctorOn(t *testing.T, checks []doctor.Check, args ...string) (runResult, doctor.Request) {
	t.Helper()

	root := t.TempDir()
	testfs.Write(t, root+"/"+laravel.ArtisanFile, "")

	var asked doctor.Request

	process := testHost(t, false, nil, new(fakeServer).serve)
	process.doctor = func(_ context.Context, _ workspace.Process, request doctor.Request) (doctor.Report, error) {
		asked = request

		return doctor.Report{Root: request.Root, Checks: checks}, nil
	}

	got := runWith(t, process, append([]string{"-C", root, doctorName}, args...)...)
	if asked.Root != root {
		t.Errorf("checked %q, want %q", asked.Root, root)
	}

	return got, asked
}

func TestDoctorExitsByItsWorstCheck(t *testing.T) {
	t.Parallel()

	fine := doctor.Check{Name: "env_file", Status: doctor.Pass, Detail: ""}
	warned := doctor.Check{Name: "env_keys", Status: doctor.Warn, Detail: "missing: A"}
	skipped := doctor.Check{Name: "migrations", Status: doctor.Skip, Detail: "no php"}
	failed := doctor.Check{Name: "app_key", Status: doctor.Fail, Detail: "refused\nby the host"}

	got, _ := runDoctorOn(t, []doctor.Check{fine, warned, skipped})
	if want := "ok    env_file\nwarn  env_keys    missing: A\nskip  migrations  no php\n"; got.exit != exitOK ||
		got.stdout != want {
		t.Errorf("exit = %d, stdout =\n%s\nwant %d,\n%s", got.exit, got.stdout, exitOK, want)
	}

	got, _ = runDoctorOn(t, []doctor.Check{fine, failed})
	if want := "ok     env_file\nerror  app_key   refused\n                 by the host\n"; got.exit != exitFailure ||
		got.stdout != want || !strings.Contains(got.stderr, errChecksFailed.Error()+": app_key") {
		t.Errorf(
			"exit = %d, stdout =\n%s\nstderr = %s; want %d,\n%s",
			got.exit,
			got.stdout,
			got.stderr,
			exitFailure,
			want,
		)
	}
}

func TestDoctorPassesItsFlagsAndPrintsJSON(t *testing.T) {
	t.Parallel()

	checks := []doctor.Check{{Name: "env_file", Status: doctor.Pass, Detail: ""}}

	if _, asked := runDoctorOn(t, checks); !asked.Audit || asked.EnvName != "" {
		t.Errorf("request = %+v, want the audit and the live environment", asked)
	}

	got, asked := runDoctorOn(t, checks, "--"+noAuditFlag, "--"+envFlag, "testing", jsonArg)
	if asked.Audit || asked.EnvName != "testing" {
		t.Errorf("request = %+v, want no audit in testing", asked)
	}

	var report doctor.Report

	err := json.Unmarshal([]byte(got.stdout), &report)
	if err != nil || !reflect.DeepEqual(report.Checks, checks) {
		t.Errorf("stdout = %q (%v), want the checks as JSON", got.stdout, err)
	}
}
