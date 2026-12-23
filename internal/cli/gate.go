package cli

import (
	"fmt"
	"io"
	"runtime"

	"github.com/stubbedev/laraveld/internal/procgroup"
)

// gateName is the argument that has laraveld run as the gate of one of its
// child processes.
const gateName = "__gate"

// runningExecutable is the program a process runs, on Linux also once its
// file was replaced or removed, as an update does.
const runningExecutable = "/proc/self/exe"

func ownGate() (procgroup.Gate, error) {
	if runtime.GOOS == "linux" {
		return procgroup.Gate{Argv: []string{runningExecutable, gateName}}, nil
	}

	executable, err := ownExecutable()
	if err != nil {
		return procgroup.Gate{}, err
	}

	return procgroup.Gate{Argv: []string{executable, gateName}}, nil
}

func passGate(args []string, stderr io.Writer) int {
	err := procgroup.PassGate(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, statusPrefix+"%v\n", err)

		return exitFailure
	}

	return exitOK
}
