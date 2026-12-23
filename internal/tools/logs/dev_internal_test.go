package logs

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/mcptool/mcptooltest"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const (
	serverPart = "serve"
	queuePart  = "queue:default"
	partLine   = "listening"
)

// loggedParts is the state directory of a session whose parts each wrote lines.
func loggedParts(t *testing.T, lines string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "app")

	session, err := rundir.Open(t.Context(), dir, rundir.State{
		Root: "/app", PID: os.Getpid(), Command: "up", StartedAt: time.Now().UTC(),
		Parts: []rundir.Part{rundir.Starting(serverPart), rundir.Starting(queuePart)},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = session.Close() })

	for name, log := range session.Logs() {
		_, err = io.WriteString(log, name+" "+lines)
		if err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestDevLogShowsEachPartPrefixedOrOneAlone(t *testing.T) {
	t.Parallel()

	dir := loggedParts(t, partLine+"\n")

	result, err := devLog(dir, devArgs(""))
	if err != nil ||
		mcptooltest.Text(t, result, mcptool.TOON) != stack.Prefixed(queuePart, queuePart+" "+partLine)+"\n"+
			stack.Prefixed(serverPart, serverPart+" "+partLine) {
		t.Fatalf("logs source=dev = %q, %v", mcptooltest.Text(t, result, mcptool.TOON), err)
	}

	result, err = devLog(dir, devArgs(serverPart))
	if err != nil || mcptooltest.Text(t, result, mcptool.TOON) != serverPart+" "+partLine {
		t.Fatalf("logs source=dev name=%s = %q, %v", serverPart, mcptooltest.Text(t, result, mcptool.TOON), err)
	}

	result, err = devLog(dir, devArgs("nope"))
	if err != nil || !mcptooltest.Failed(result) {
		t.Fatalf("logs source=dev name=nope = %+v, %v; want a tool error", result, err)
	}
}

func TestDevLogSearchesPastTheLinesShown(t *testing.T) {
	t.Parallel()

	dir := loggedParts(t, "needle\none\ntwo\n")

	args := devArgs(serverPart)
	args.Limit = 1
	args.Search = "NEEDLE"

	result, err := devLog(dir, args)
	if err != nil {
		t.Fatal(err)
	}

	if got := mcptooltest.Text(t, result, mcptool.TOON); !strings.Contains(got, "needle") {
		t.Errorf("search shows %q, want the line further up", got)
	}
}

func TestDevLogPositionFailsOnceLinesAreDropped(t *testing.T) {
	t.Parallel()

	lines := []string{"one", "two", "three", "four"}
	position := positionIn(lines[:3], 2)

	if grown := positionIn(lines, 2); grown != position {
		t.Errorf("position after the log grew = %+v, want %+v", grown, position)
	}

	if dropped := positionIn(lines[1:], 2); dropped == position {
		t.Error("position is the same after the log dropped its first line")
	}
}

func devArgs(part string) logsArgs {
	return logsArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(),
		Source: sourceDev, Name: part, Level: levelDebug, Search: "", Full: false, Limit: defaultLimit,
	}
}
