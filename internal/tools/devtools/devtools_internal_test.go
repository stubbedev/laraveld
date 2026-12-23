package devtools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/mcptool/mcptooltest"
	"github.com/stubbedev/laraveld/internal/rundir"
)

const (
	devTestPart = "serve"
	devTestRoot = "/app"
)

func openDevSession(t *testing.T, dir string, parts ...rundir.Part) *rundir.Session {
	t.Helper()

	session, err := rundir.Open(t.Context(), dir, rundir.State{
		Root:      devTestRoot,
		PID:       os.Getpid(),
		Command:   "up",
		StartedAt: time.Now().UTC(),
		Parts:     parts,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		err := session.Close()
		if err != nil {
			t.Error(err)
		}
	})

	return session
}

func TestDevStatusWithNothingRunningSaysHowToStart(t *testing.T) {
	t.Parallel()

	result, err := statusOf(
		filepath.Join(t.TempDir(), "app"),
		devTestRoot,
	)
	if err != nil {
		t.Fatal(err)
	}

	var got stoppedStack

	err = json.Unmarshal([]byte(mcptooltest.Text(t, result, mcptool.JSON)), &got)
	if err != nil || got.Running || got.Start != `laraveld -C "/app" up` {
		t.Fatalf(
			"dev_status = %s (%v), want running false and the start command",
			mcptooltest.Text(t, result, mcptool.JSON),
			err,
		)
	}
}

func TestDevStatusReportsEveryRunningPart(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "app")
	serve := rundir.Starting(devTestPart)
	serve.Host, serve.Port = "127.0.0.1", 8000
	session := openDevSession(t, dir, serve)

	err := session.State().Update(devTestPart, func(part rundir.Part) rundir.Part { return part.Start(42) })
	if err != nil {
		t.Fatal(err)
	}

	result, err := statusOf(dir, devTestRoot)
	if err != nil {
		t.Fatal(err)
	}

	var got rundir.Status

	err = json.Unmarshal([]byte(mcptooltest.Text(t, result, mcptool.JSON)), &got)
	if err != nil || !got.Running || len(got.Parts()) != 1 {
		t.Fatalf("dev_status = %s (%v), want one running part", mcptooltest.Text(t, result, mcptool.JSON), err)
	}

	if part := got.Parts()[0]; part.Name != devTestPart || part.State != rundir.PhaseRunning || part.PID != 42 ||
		part.Port != 8000 {
		t.Fatalf("part %+v, want %s running as pid 42 on 8000", part, devTestPart)
	}
}

func TestDevRestartWithNothingRunningIsAToolError(t *testing.T) {
	t.Parallel()

	result, err := restartIn(
		t.Context(),
		filepath.Join(t.TempDir(), "app"),
		devTestRoot,
		[]string{devTestPart},
	)
	if err != nil || !mcptooltest.Failed(result) ||
		!strings.Contains(mcptooltest.Text(t, result, mcptool.JSON), "laraveld") {
		t.Fatalf("dev_restart = %+v, %v; want a tool error naming the start command", result, err)
	}
}
