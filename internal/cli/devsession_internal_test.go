package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/clock/clocktest"
	"github.com/stubbedev/laraveld/internal/procgroup/procstate"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/testwait"
	"github.com/stubbedev/laraveld/version"
)

func (a fakeApp) run(t *testing.T, args ...string) runResult {
	t.Helper()

	return runWith(t, testHost(t, false, a.environ, new(fakeServer).serve), a.argv(args)...)
}

func (a fakeApp) argv(args []string) []string {
	return append([]string{"-C", a.root}, args...)
}

func (a fakeApp) runOn(t *testing.T, clk clock.Clock, args ...string) <-chan runResult {
	t.Helper()

	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	process := testHost(t, false, a.environ, new(fakeServer).serve)
	process.stdout, process.stderr, process.clock = stdout, stderr, clk

	ctx := t.Context()
	result := make(chan runResult, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)

		exit := run(ctx, a.argv(args), process)
		result <- runResult{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
	}()

	t.Cleanup(func() { <-done })

	return result
}

func (a fakeApp) runtimeDir(t *testing.T) string {
	t.Helper()

	dir, err := rundir.Dir(a.environ[rundir.StateHomeEnv], a.root)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func (a fakeApp) restart(t *testing.T, names ...string) []rundir.Part {
	t.Helper()

	got := a.run(t, slices.Concat([]string{jsonArg, restartName}, names)...)
	if got.exit != exitOK {
		t.Fatalf("restart exit = %d, want %d; stderr: %s", got.exit, exitOK, got.stderr)
	}

	var parts []rundir.Part

	err := json.Unmarshal([]byte(got.stdout), &parts)
	if err != nil {
		t.Fatalf("decode the restarted parts %q: %v", got.stdout, err)
	}

	return parts
}

func TestWhatAKilledUpLeftIsNotRunningAndTheNextUpStarts(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	dir := app.runtimeDir(t)

	left, err := json.Marshal(rundir.State{
		Root:      app.root,
		PID:       procstate.UnusedPID,
		Command:   upName,
		StartedAt: time.Now().UTC(),
		Parts:     []rundir.Part{rundir.Starting(partA).Start(procstate.UnusedPID)},
	})
	if err != nil {
		t.Fatal(err)
	}

	testfs.Mkdir(t, dir)
	testfs.Write(t, filepath.Join(dir, "state."+strconv.Itoa(procstate.UnusedPID)+".json"), string(left))

	if got := app.run(t, statusName); got.exit != exitNotFound {
		t.Fatalf("status exit = %d, want %d; stderr: %s", got.exit, exitNotFound, got.stderr)
	}

	live := app.up(t, jsonArg, "--"+onlyFlag, partA)
	awaitEvents(t, live, supervise.Started, partA)

	if got := app.run(t, statusName); got.exit != exitOK || !strings.Contains(got.stdout, partA) {
		t.Fatalf("status exit = %d, stdout = %q, want %d listing %s; stderr: %s", got.exit, got.stdout, exitOK,
			partA, got.stderr)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	kept, err := os.ReadDir(dir)
	if err != nil || len(kept) != 1 || kept[0].Name() != "logs" {
		t.Fatalf("the runtime dir after a clean exit holds %v, %v; want only the logs", kept, err)
	}
}

func TestRestartServeRestartsOnlyServe(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, jsonArg)
	started := awaitEvents(t, live, supervise.Started, serveName, partA, partB)

	parts := app.restart(t, serveName)
	if len(parts) != 1 || parts[0].Name != serveName || parts[0].State != rundir.PhaseRunning ||
		parts[0].PID == started[serveName].PID {
		t.Fatalf("restart printed %+v, want %s running with a new pid", parts, serveName)
	}

	restarted := awaitEvents(t, live, supervise.Restarted, serveName)
	if restarted[serveName].Why != supervise.ReasonRequest {
		t.Fatalf("restart reason %q, want %q", restarted[serveName].Why, supervise.ReasonRequest)
	}

	got := app.run(t, restartName, "nope")
	if got.exit != exitNotFound || !strings.Contains(got.stderr, partA) {
		t.Fatalf("restart nope exit = %d, stderr = %q; want %d listing the parts", got.exit, got.stderr, exitNotFound)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}

func TestStatusWaitsForTheServerToAcceptConnections(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, jsonArg, "--"+onlyFlag, serveName)
	awaitEvents(t, live, supervise.Started, serveName)

	if got := app.run(t, statusName, "--"+waitFlag, "--"+timeoutFlag, "300ms"); got.exit != exitTimeout {
		t.Fatalf(
			"status --wait exit = %d, want %d while nothing listens; stderr: %s",
			got.exit,
			exitTimeout,
			got.stderr,
		)
	}

	clk := clocktest.New(time.Unix(0, 0))
	waited := app.runOn(t, clk, statusName, "--"+waitFlag)

	clk.Next(t, waitEvery)

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp",
		net.JoinHostPort(serve.DefaultHost, app.environ[serve.PortVar]))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	clk.Advance(waitEvery)

	select {
	case got := <-waited:
		if got.exit != exitOK {
			t.Fatalf("status --wait exit = %d, want %d once the port opens; stderr: %s", got.exit, exitOK, got.stderr)
		}
	case <-time.After(testwait.Timeout):
		t.Fatalf("status --wait did not return within %v of the port opening", testwait.Timeout)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if got := app.run(t, statusName); got.exit != exitNotFound {
		t.Fatalf("status exit = %d after stop, want %d", got.exit, exitNotFound)
	}
}

func TestStopEndsTheRunningUp(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, jsonArg, "--"+onlyFlag, partA)
	awaitEvents(t, live, supervise.Started, partA)

	if got := app.run(t, stopName); got.exit != exitOK {
		t.Fatalf("stop exit = %d, want %d; stderr: %s", got.exit, exitOK, got.stderr)
	}

	if exit := live.wait(); exit != exitOK {
		t.Fatalf("up exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}

func TestLogsShowEachPartsOutput(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)

	if got := app.run(t, logsName); got.exit != exitNotFound {
		t.Fatalf("logs exit = %d with nothing run, want %d", got.exit, exitNotFound)
	}

	live := app.up(t, jsonArg, "--"+onlyFlag, partA+","+partB)
	awaitEvents(t, live, supervise.Started, partA, partB)

	for _, name := range []string{partA, partB} {
		awaitStderr(t, live, name+strings.Repeat(" ", len(version.Name)-len(name))+" | "+partOutput)
	}

	got := app.run(t, logsName)
	if got.exit != exitOK || !strings.Contains(got.stdout, stack.Prefixed(partA, partOutput)+"\n") ||
		!strings.Contains(got.stdout, stack.Prefixed(partB+" ", partOutput)+"\n") {
		t.Fatalf("logs exit = %d, stdout = %q; want both parts' output", got.exit, got.stdout)
	}

	got = app.run(t, logsName, partA)
	if got.exit != exitOK || got.stdout != partOutput+"\n" {
		t.Fatalf("logs %s exit = %d, stdout = %q; want its output alone", partA, got.exit, got.stdout)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}
