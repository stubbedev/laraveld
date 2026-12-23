// Package cli is laraveld's command line: one cobra command tree, one output
// contract and one table of exit codes for every command.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/mcpserver"
	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/reaper"
	"github.com/stubbedev/laraveld/internal/tools/doctor"
	"github.com/stubbedev/laraveld/internal/watchshare"
	"github.com/stubbedev/laraveld/internal/workspace"
)

const signalBuffer = 2

var errStopping = errors.New("stopping: no new processes are started")

type host struct {
	stdin          io.ReadCloser
	stdout         io.Writer
	stderr         io.Writer
	stdinTerminal  bool
	stdoutTerminal bool
	stderrTerminal bool
	stdoutWidth    int
	stderrWidth    int
	getenv         func(key string) string
	environ        func() []string
	serveMCP       func(ctx context.Context, process workspace.Process, transport mcpserver.Transport) error
	doctor         func(ctx context.Context, process workspace.Process, request doctor.Request) (doctor.Report, error)
	groups         *groupSet
	clock          clock.Clock
	openURL        opener
	spawnWatcher   watchshare.Spawner
}

// Main runs laraveld with args (the arguments after the program name) on the
// given standard streams and returns the process exit code. The first SIGINT,
// SIGTERM or SIGHUP cancels the context every command runs under, so it stops
// its processes gracefully; a second one kills every process group still
// running and makes the exit code 130. Before the first child process starts,
// a reaper process is started that stops every process group still running
// once laraveld ends, however it ends. With gateName, Main passes the gate of a
// child process instead, before it handles any signal, since those are for the
// command behind the gate.
func Main(args []string, stdin io.ReadCloser, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == gateName {
		return passGate(args[1:], stderr)
	}

	signals := make(chan os.Signal, signalBuffer)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)

	defer signal.Stop(signals)

	gate, err := ownGate()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, statusPrefix+"%v\n", err)

		return exitFailure
	}

	groups := newGuardedGroupSet(reaper.NewGuard(spawnReaper), gate)

	exit := runSignalled(context.Background(), args, host{
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderr,
		stdinTerminal:  isTerminal(stdin),
		stdoutTerminal: isTerminal(stdout),
		stderrTerminal: isTerminal(stderr),
		stdoutWidth:    terminalWidth(stdout),
		stderrWidth:    terminalWidth(stderr),
		getenv:         os.Getenv,
		environ:        os.Environ,
		serveMCP:       mcpserver.Run,
		doctor:         doctor.Run,
		groups:         groups,
		clock:          clock.System{},
		openURL:        openInBrowser,
		spawnWatcher:   spawnWatcher,
	}, signals)

	err = groups.close()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, statusPrefix+"%v\n", err)

		return max(exit, exitFailure)
	}

	return exit
}

// runSignalled runs args on process until it is done: the first of signals
// cancels its context, the second kills every process group process.groups
// started and makes the exit code 130.
func runSignalled(ctx context.Context, args []string, process host, signals <-chan os.Signal) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	done := make(chan struct{})

	var killed atomic.Bool

	go escalate(signals, done, cancel, func() {
		killed.Store(true)

		err := process.groups.kill()
		if err != nil {
			_, _ = fmt.Fprintf(process.stderr, statusPrefix+"%v\n", err)
		}
	})

	exit := run(ctx, args, process)

	close(done)

	if killed.Load() {
		return exitInterrupted
	}

	return exit
}

func escalate(signals <-chan os.Signal, done <-chan struct{}, steps ...func()) {
	for _, step := range steps {
		select {
		case <-signals:
			step()
		case <-done:
			return
		}
	}
}

func run(ctx context.Context, args []string, process host) int {
	env := newEnv(process)

	root := newRootCmd(env) //nolint:contextcheck // commands take ctx from ExecuteContext below via cmd.Context()
	root.SetArgs(args)
	root.SetIn(process.stdin)
	root.SetOut(process.stdout)
	root.SetErr(process.stderr)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitOK
	}

	outcome := classify(err)
	env.Output().report(err, outcome)

	return outcome.exit
}

func isTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	if !ok {
		return false
	}

	info, err := file.Stat()

	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// groupGuard has the process groups a groupSet starts stopped should
// laraveld end without stopping them.
type groupGuard interface {
	Ready() error
	Watch(pgid int) error
	Release(pgid int)
	Close() error
}

type groupSet struct {
	mu      sync.Mutex
	guard   groupGuard
	gate    procgroup.Gate
	live    map[*procgroup.Group]struct{}
	stopped bool
}

func newGuardedGroupSet(guard groupGuard, gate procgroup.Gate) *groupSet {
	return &groupSet{mu: sync.Mutex{}, guard: guard, gate: gate, live: map[*procgroup.Group]struct{}{}, stopped: false}
}

// start runs spec once the guard has its group, so no command outlives
// laraveld, whenever laraveld is killed.
func (s *groupSet) start(spec procgroup.Spec) (*procgroup.Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return nil, fmt.Errorf("start %q: %w", spec.Argv, errStopping)
	}

	err := s.guard.Ready()
	if err != nil {
		return nil, fmt.Errorf("run %q: %w", spec.Argv, err)
	}

	group, err := s.gate.Start(spec, s.guard.Watch)
	if err != nil {
		return nil, fmt.Errorf("run a child process: %w", err)
	}

	s.live[group] = struct{}{}

	go func() {
		<-group.Done()
		s.guard.Release(group.PID())
		s.mu.Lock()
		delete(s.live, group)
		s.mu.Unlock()
	}()

	return group, nil
}

func (s *groupSet) close() error {
	err := s.guard.Close()
	if err != nil {
		return fmt.Errorf("stop the reaper: %w", err)
	}

	return nil
}

func (s *groupSet) kill() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopped = true

	var errs []error

	for group := range s.live {
		err := group.Kill()
		if err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
