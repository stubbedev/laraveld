package logs

import (
	"io"
	"os"
	"path/filepath"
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

func TestDevLogShowsEachPartPrefixedOrOneAlone(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "app")

	session, err := rundir.Open(t.Context(), dir, rundir.State{
		Root: "/app", PID: os.Getpid(), Command: "up", StartedAt: time.Now().UTC(),
		Parts: []rundir.Part{rundir.Starting(serverPart), rundir.Starting(queuePart)},
	})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = session.Close() }()

	for name, log := range session.Logs() {
		_, err = io.WriteString(log, name+" "+partLine+"\n")
		if err != nil {
			t.Fatal(err)
		}
	}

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

func devArgs(part string) logsArgs {
	return logsArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(),
		Source: sourceDev, Name: part, Level: "", Limit: defaultLimit,
	}
}
