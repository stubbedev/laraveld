//go:build unix

package procgroup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"syscall"
)

// The descriptors a gate process inherits, in the order of cmd.ExtraFiles.
const (
	admissionFD = 3
	failureFD   = 4
)

var errGateArgs = errors.New("procgroup: a gate needs the path and the arguments of a command")

// Gate starts commands that do not run before their process group has been
// admitted. Argv is a command that calls PassGate with the arguments added to
// it: it leads the group first, and becomes the command under the same process
// ID once admitted.
type Gate struct {
	Argv []string
}

// Start is the package's Start, except that the command runs only once admit
// has returned nil for the group's ID. When admit fails, or this process ends
// before it returned, the command never runs.
func (g Gate) Start(spec Spec, admit func(pgid int) error) (*Group, error) {
	command, err := spec.command()
	if err != nil {
		return nil, err
	}

	entry, err := newGatePipes()
	if err != nil {
		return nil, fmt.Errorf("start %q: %w", spec.Argv, err)
	}

	defer entry.close()

	path := command.Path
	command.Path = g.Argv[0]
	command.Args = slices.Concat(g.Argv, []string{path}, spec.Argv)
	command.ExtraFiles = []*os.File{entry.admitted, entry.failing}

	group, err := launch(command, spec.Argv)
	if err != nil {
		return nil, err
	}

	_ = entry.admitted.Close()
	_ = entry.failing.Close()

	err = admit(group.pid)
	if err != nil {
		_ = entry.admit.Close()

		<-group.done

		return nil, fmt.Errorf("start %q: %w", spec.Argv, err)
	}

	err = entry.open(path)
	if err != nil {
		<-group.done

		return nil, fmt.Errorf("start %q: %w", spec.Argv, err)
	}

	return group, nil
}

// gatePipes are a pipe that admits the command, by a byte written to it, and
// one that carries the error of a command that cannot run, and ends when it
// does.
type gatePipes struct {
	admitted, admit  *os.File
	failure, failing *os.File
}

func newGatePipes() (gatePipes, error) {
	admitted, admit, err := os.Pipe()
	if err != nil {
		return gatePipes{}, fmt.Errorf("create the pipe that admits it: %w", err)
	}

	failure, failing, err := os.Pipe()
	if err != nil {
		return gatePipes{}, errors.Join(
			fmt.Errorf("create the pipe for its error: %w", err), admitted.Close(), admit.Close(),
		)
	}

	return gatePipes{admitted: admitted, admit: admit, failure: failure, failing: failing}, nil
}

// open admits the command at path and returns why it cannot run, once it runs or
// cannot. A gate process killed meanwhile is a command that ran and ended.
func (p gatePipes) open(path string) error {
	_, err := p.admit.Write([]byte{1})
	if err != nil && !errors.Is(err, syscall.EPIPE) {
		return fmt.Errorf("admit it: %w", err)
	}

	failure, err := io.ReadAll(p.failure)
	if err != nil {
		return fmt.Errorf("read whether it runs: %w", err)
	}

	if len(failure) == 0 {
		return nil
	}

	code, err := strconv.Atoi(string(failure))
	if err != nil {
		return fmt.Errorf("read why it does not run: %w", err)
	}

	return &os.PathError{Op: "exec", Path: path, Err: syscall.Errno(code)}
}

func (p gatePipes) close() {
	for _, file := range []*os.File{p.admitted, p.admit, p.failure, p.failing} {
		_ = file.Close()
	}
}

// PassGate is what a Gate's Argv runs, with the arguments added to it: it
// waits to be admitted and replaces this process by the command. It returns
// when the command is not admitted or cannot run, which Gate.Start reports.
func PassGate(args []string) error {
	if len(args) <= 1 {
		return errGateArgs
	}

	syscall.CloseOnExec(admissionFD)
	syscall.CloseOnExec(failureFD)

	admitted, err := os.NewFile(admissionFD, "admission").Read(make([]byte, 1))
	if admitted == 0 {
		if errors.Is(err, io.EOF) {
			return nil
		}

		return fmt.Errorf("wait to be admitted: %w", err)
	}

	//nolint:gosec // the command Gate.Start was asked to run
	err = syscall.Exec(args[0], args[1:], os.Environ())

	var code syscall.Errno
	if !errors.As(err, &code) {
		return fmt.Errorf("run %q: %w", args[1:], err)
	}

	_, err = os.NewFile(failureFD, "failure").WriteString(strconv.Itoa(int(code)))
	if err != nil {
		return fmt.Errorf("report that %q cannot run: %w", args[1:], err)
	}

	return nil
}
