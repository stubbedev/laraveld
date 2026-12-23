//go:build unix

// Package lazy runs a network-facing part of the stack on demand: it holds
// the part's public port itself, starts the part on the first connection,
// proxies every connection to the internal port the part listens on, and
// stops the part once no connection has been open for a while.
package lazy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	// StartTimeout is how long a connection waits for a started part to
	// accept on its internal port; a frontend dev server compiles slowly.
	StartTimeout = 2 * time.Minute

	// A connection dials a started part's internal port again after waiting
	// retryShare of the time it has already waited, so it sees a part that
	// starts fast at once and hardly dials one that starts slowly.
	retryShare   = 20
	retryFloor   = 5 * time.Millisecond
	retryCeiling = 100 * time.Millisecond

	network     = "tcp"
	dialTimeout = time.Second
)

// Kind names a lifecycle event of a lazy part.
type Kind string

const (
	// Idle is emitted once the part's public port is held and the part does
	// not run: at first, and each time it stopped again.
	Idle Kind = "idle"
	// Waking is emitted when a connection starts the part.
	Waking Kind = "waking"
	// Unreachable is emitted when a connection gave up waiting for the part
	// to accept on its internal port.
	Unreachable Kind = "unreachable"
)

// Event is one lifecycle event of a lazy part. Fields that do not apply to
// Kind are zero and omitted from JSON.
type Event struct {
	At   time.Time `json:"at"`
	Kind Kind      `json:"event"`
	Name string    `json:"name"`
	// After is the idle period that stopped the part, for Idle.
	After supervise.Millis `json:"after_ms,omitempty"`
	// Error is why the part ended by itself, for Idle, or why a connection
	// could not reach it, for Unreachable.
	Error string `json:"error,omitempty"`
}

// String renders e as a status line.
func (e Event) String() string {
	line := e.Name + ": " + string(e.Kind)
	if e.After != 0 {
		line += " after=" + e.After.String()
	}

	if e.Error != "" {
		line += " error=" + e.Error
	}

	return line
}

// Part is what Serve runs on demand.
type Part struct {
	// Name identifies the part in events.
	Name string
	// Public is the host:port Serve listens on for the part's clients.
	Public string
	// Plan decides, at each start of the part, where that start listens and
	// how it runs. Nothing holds the address between two starts, so one
	// planned for an earlier start may have been taken since. An error ends
	// the start as an error of Server.Run does.
	Plan func(ctx context.Context) (Server, error)
	// Watch starts watching the app's files for one start of the part, until
	// ctx ends, and returns once no later change is missed; nil for a part
	// that does not watch them. The part starts after it, so it never runs
	// code changed behind its back, and nothing is watched while the part does
	// not run. An error ends the start as an error of Server.Run does.
	Watch func(ctx context.Context) (<-chan watch.Batch, error)
}

// Server is one start of a part.
type Server struct {
	// Address is the host:port the part listens on once Run started it.
	Address string
	// Run runs the part until its ctx ends; it may return earlier, when the
	// part gave up.
	Run stack.Runner
}

// Deps are the effects and settings Serve runs with.
type Deps struct {
	// Listen listens on a host:port.
	Listen func(ctx context.Context, address string) (net.Listener, error)
	// Dial connects to a host:port.
	Dial func(ctx context.Context, address string) (net.Conn, error)
	// Clock times the idle period and the start timeout, and stamps events.
	Clock clock.Clock
	// Idle is how long the part runs without an open connection.
	Idle time.Duration
	// StartTimeout bounds how long a connection waits for the part to accept.
	StartTimeout time.Duration
	// Events receives every lifecycle event, from one goroutine at a time.
	Events func(Event)
}

var (
	errNoAccept = errors.New("does not accept connections")
	errGone     = errors.New("stopped before it accepted the connection")
)

// Listen listens on address over TCP.
func Listen(ctx context.Context, address string) (net.Listener, error) {
	listener, err := new(net.ListenConfig).Listen(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", address, err)
	}

	return listener, nil
}

// Dial connects to address over TCP, giving up after a second.
func Dial(ctx context.Context, address string) (net.Conn, error) {
	dialer := new(net.Dialer)
	dialer.Timeout = dialTimeout

	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}

	return conn, nil
}

type run struct {
	address  string
	cancel   context.CancelFunc
	done     chan struct{}
	err      error
	restarts chan stack.Restart
	stopping bool
	idled    bool
}

func (r *run) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

type activator struct {
	part     Part
	deps     Deps
	restarts <-chan stack.Restart
	accepted chan net.Conn
	closed   chan error
	conns    int
	pending  []net.Conn
	run      *run
	relaying func()
	idle     <-chan time.Time
	stopIdle func() bool
	proxies  sync.WaitGroup
}

// Serve listens on part.Public until ctx ends. The first connection starts
// the Server part.Plan returns, with a Feed of its own; every connection is
// proxied to that Server's Address, dialled again until it accepts, its Run
// returns or StartTimeout passes. Once no connection has been open for
// deps.Idle, Run's ctx is cancelled; connections arriving while it stops wait
// and start it again. When Run returns by itself, the connections still
// waiting for it are closed, and the next one starts it again. While the part
// does not run, restart requests are answered at once; while it runs, they are
// passed on. Serve returns once ctx has ended and the part, the listener and
// every connection are closed; it returns an error when it cannot listen, and
// the error of a run of the part that ctx ended; a run that returned earlier
// is reported by its Idle event.
func Serve(ctx context.Context, part Part, deps Deps, restarts <-chan stack.Restart) error {
	listener, err := deps.Listen(ctx, part.Public)
	if err != nil {
		return fmt.Errorf("%s: %w", part.Name, err)
	}

	act := &activator{
		part:     part,
		deps:     deps,
		restarts: restarts,
		accepted: make(chan net.Conn),
		closed:   make(chan error),
		conns:    0,
		pending:  nil,
		run:      nil,
		relaying: func() {},
		idle:     nil,
		stopIdle: nil,
		proxies:  sync.WaitGroup{},
	}

	var accepting sync.WaitGroup

	accepting.Go(func() { act.accept(ctx, listener) })

	act.relay(func(done <-chan struct{}) { drain(done, act.restarts) })
	act.emit(act.event(Idle))
	runErr := act.loop(ctx)

	closeErr := listener.Close()
	if errors.Is(closeErr, net.ErrClosed) {
		closeErr = nil
	}

	accepting.Wait()
	act.proxies.Wait()

	if closeErr != nil {
		closeErr = fmt.Errorf("%s: close %s: %w", part.Name, part.Public, closeErr)
	}

	return errors.Join(runErr, closeErr)
}

func (act *activator) accept(ctx context.Context, listener net.Listener) {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()

	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}

		select {
		case act.accepted <- conn:
		case <-ctx.Done():
			_ = conn.Close()

			return
		}
	}
}

func (act *activator) loop(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return act.shutdown()
		case conn := <-act.accepted:
			act.admit(ctx, conn)
		case err := <-act.closed:
			act.release(err)
		case <-act.idle:
			act.idle, act.stopIdle = nil, nil
			act.stop()
		case <-act.runDone():
			act.finished(ctx)
		}
	}
}

func (act *activator) admit(ctx context.Context, conn net.Conn) {
	switch {
	case act.run == nil:
		act.start(ctx)
	case act.run.stopping:
		act.pending = append(act.pending, conn)

		return
	default:
	}

	act.dispatch(ctx, conn)
}

func (act *activator) start(ctx context.Context) {
	act.emit(act.event(Waking))

	server, planErr := act.part.Plan(ctx)
	runCtx, cancel := context.WithCancel(ctx)
	started := &run{
		address:  server.Address,
		cancel:   cancel,
		done:     make(chan struct{}),
		err:      planErr,
		restarts: make(chan stack.Restart),
		stopping: false,
		idled:    false,
	}

	if planErr != nil {
		close(started.done)
	} else {
		go func() {
			defer close(started.done)

			started.err = act.runServer(runCtx, server, started.restarts)
		}()
	}

	act.run = started
	act.relay(func(done <-chan struct{}) { forward(done, act.restarts, started.restarts) })
}

// runServer runs server until ctx ends, with the changes to its files from
// before it starts.
func (act *activator) runServer(ctx context.Context, server Server, restarts <-chan stack.Restart) error {
	if act.part.Watch == nil {
		return server.Run(ctx, stack.Feed{Changes: nil, Restarts: restarts})
	}

	changes, err := act.part.Watch(ctx)

	switch {
	case ctx.Err() != nil:
		return nil //nolint:nilerr // a run that ctx ended did not fail
	case err != nil:
		return err
	default:
		return server.Run(ctx, stack.Feed{Changes: changes, Restarts: restarts})
	}
}

func (act *activator) dispatch(ctx context.Context, conn net.Conn) {
	act.conns++
	act.disarm()

	target := act.run

	act.proxies.Go(func() {
		err := act.proxy(ctx, conn, target)

		select {
		case act.closed <- err:
		case <-ctx.Done():
		}
	})
}

func (act *activator) release(err error) {
	act.conns--

	if err != nil {
		event := act.event(Unreachable)
		event.Error = err.Error()
		act.emit(event)
	}

	if act.conns == 0 && act.run != nil && !act.run.stopping {
		act.idle, act.stopIdle = act.deps.Clock.Timer(act.deps.Idle)
	}
}

func (act *activator) disarm() {
	if act.stopIdle != nil {
		act.stopIdle()
	}

	act.idle, act.stopIdle = nil, nil
}

func (act *activator) stop() {
	if act.run == nil || act.run.stopping || act.conns > 0 {
		return
	}

	act.run.stopping, act.run.idled = true, true
	act.run.cancel()
}

func (act *activator) finished(ctx context.Context) {
	ended := act.run
	act.run = nil
	act.disarm()
	act.relay(func(done <-chan struct{}) { drain(done, act.restarts) })
	ended.cancel()

	event := act.event(Idle)
	event.Error = supervise.ErrorText(ended.err)

	if ended.idled {
		event.After = supervise.Millis(act.deps.Idle)
	}

	act.emit(event)

	if len(act.pending) == 0 {
		return
	}

	waiting := act.pending
	act.pending = nil

	act.start(ctx)

	for _, conn := range waiting {
		act.dispatch(ctx, conn)
	}
}

func (act *activator) shutdown() error {
	act.disarm()
	act.relaying()

	for _, conn := range act.pending {
		_ = conn.Close()
	}

	act.pending = nil

	if act.run == nil {
		return nil
	}

	act.run.cancel()
	<-act.run.done

	return act.run.err
}

func (act *activator) runDone() <-chan struct{} {
	if act.run == nil {
		return nil
	}

	return act.run.done
}

func (act *activator) relay(relay func(done <-chan struct{})) {
	act.relaying()

	done := make(chan struct{})

	var relaying sync.WaitGroup

	relaying.Go(func() { relay(done) })

	act.relaying = func() {
		close(done)
		relaying.Wait()
	}
}

func forward(done <-chan struct{}, from <-chan stack.Restart, target chan<- stack.Restart) {
	for {
		select {
		case <-done:
			return
		case restart := <-from:
			select {
			case target <- restart:
			case <-done:
				close(restart.Done)

				return
			}
		}
	}
}

func drain(done <-chan struct{}, from <-chan stack.Restart) {
	for {
		select {
		case <-done:
			return
		case restart := <-from:
			close(restart.Done)
		}
	}
}

func (act *activator) event(kind Kind) Event {
	return Event{At: act.deps.Clock.Now().UTC(), Kind: kind, Name: act.part.Name, After: 0, Error: ""}
}

func (act *activator) emit(event Event) {
	if act.deps.Events != nil {
		act.deps.Events(event)
	}
}

func (act *activator) proxy(ctx context.Context, client net.Conn, target *run) error {
	stopClient := context.AfterFunc(ctx, func() { _ = client.Close() })

	defer func() {
		stopClient()

		_ = client.Close()
	}()

	backend, err := act.connect(ctx, target)
	if errors.Is(err, errNoAccept) {
		return err
	}

	if err != nil {
		return nil
	}

	stopBackend := context.AfterFunc(ctx, func() { _ = backend.Close() })

	defer func() {
		stopBackend()

		_ = backend.Close()
	}()

	var upstream sync.WaitGroup

	upstream.Go(func() { pipe(backend, client) })
	pipe(client, backend)
	upstream.Wait()

	return nil
}

func (act *activator) connect(ctx context.Context, target *run) (net.Conn, error) {
	since := act.deps.Clock.Now()

	for {
		if target.ended() {
			return nil, fmt.Errorf("%s: %w", act.part.Name, errGone)
		}

		conn, err := act.deps.Dial(ctx, target.address)
		if err == nil {
			return conn, nil
		}

		waited := act.deps.Clock.Now().Sub(since)
		if waited >= act.deps.StartTimeout {
			return nil, fmt.Errorf("%s %w after %v: %w", target.address, errNoAccept, act.deps.StartTimeout, err)
		}

		fire, stop := act.deps.Clock.Timer(retryAfter(waited))

		select {
		case <-fire:
		case <-target.done:
			stop()
		case <-ctx.Done():
			stop()

			return nil, fmt.Errorf("%s: %w", act.part.Name, ctx.Err())
		}
	}
}

func retryAfter(waited time.Duration) time.Duration {
	return min(max(waited/retryShare, retryFloor), retryCeiling)
}

type writeCloser interface {
	CloseWrite() error
}

func pipe(dst, src net.Conn) {
	_, err := io.Copy(dst, src)

	half, ok := dst.(writeCloser)
	if err != nil || !ok {
		_ = dst.Close()
		_ = src.Close()

		return
	}

	_ = half.CloseWrite()
}
