//go:build unix

package procgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/testwait"
)

const gateArg = "__gate"

var errRefused = errors.New("refused")

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == gateArg {
		err := PassGate(os.Args[2:])
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)

			os.Exit(1)
		}

		os.Exit(0)
	}

	m.Run()
}

func testGate() Gate { return Gate{Argv: []string{os.Args[0], gateArg}} }

func admitted(int) error { return nil }

func TestGateRunsTheCommandOnceItsGroupIsAdmitted(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "ran")

	var out strings.Builder

	spec := argvSpec("sh", "-c", `touch "$MARKER"; echo "$$ $0 $1"; exit 3`, "zero", "a b")
	spec.Stdout = &out

	spec.Env = append(os.Environ(), "MARKER="+marker)

	var pgid int

	group, err := testGate().Start(spec, func(id int) error {
		pgid = id

		_, statErr := os.Stat(marker)
		if !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("the command ran before its group was admitted: %v", statErr)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	testwait.Closed(t, group.Done())

	if want := fmt.Sprintf("%d zero a b\n", pgid); out.String() != want || group.PID() != pgid {
		t.Errorf("printed %q as group %d, want %q", out.String(), group.PID(), want)
	}

	if code := group.ExitCode(); code != 3 {
		t.Errorf("exit code %d, want 3", code)
	}
}

func TestGateNeverRunsARefusedCommand(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "ran")

	var pgid int

	_, err := testGate().Start(argvSpec("touch", marker), func(id int) error {
		pgid = id

		return errRefused
	})
	if !errors.Is(err, errRefused) {
		t.Fatalf("start = %v, want %v", err, errRefused)
	}

	testwait.Gone(t, pgid)

	_, err = os.Stat(marker)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused command ran: %v", err)
	}
}

func TestGateReportsACommandThatCannotRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage")
	testfs.Write(t, garbage, "\x00\x01")

	err := os.Chmod(garbage, 0o700) //nolint:gosec // an executable
	if err != nil {
		t.Fatal(err)
	}

	missingDir := argvSpec(trueCmd)
	missingDir.Dir = filepath.Join(dir, "missing")

	for _, test := range []struct {
		spec Spec
		want error
	}{
		{spec: argvSpec(), want: ErrEmptyArgv},
		{spec: argvSpec("no-such-command"), want: exec.ErrNotFound},
		{spec: argvSpec(filepath.Join(dir, "missing")), want: fs.ErrNotExist},
		{spec: argvSpec(garbage), want: syscall.ENOEXEC},
		{spec: missingDir, want: fs.ErrNotExist},
	} {
		_, err := testGate().Start(test.spec, admitted)
		if !errors.Is(err, test.want) {
			t.Errorf("start %q in %q = %v, want %v", test.spec.Argv, test.spec.Dir, err, test.want)
		}
	}
}
