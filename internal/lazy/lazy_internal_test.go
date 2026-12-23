//go:build unix

package lazy

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/clock/clocktest"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/testnet"
	"github.com/stubbedev/laraveld/internal/testwait"
	"github.com/stubbedev/laraveld/internal/watch"
	"github.com/stubbedev/laraveld/internal/watch/watchtest"
)

const (
	partName  = "web"
	idle      = 10 * time.Minute
	ping      = "ping"
	eventsCap = 64
)

var errGaveUp = errors.New("gave up")

type harness struct {
	clock  *clocktest.Fake
	public string
	events chan Event
	cancel context.CancelFunc
	served chan error
}

func always(address string, runner stack.Runner) func(context.Context) (Server, error) {
	return func(context.Context) (Server, error) { return Server{Address: address, Run: runner}, nil }
}

type planner = func(context.Context) (Server, error)

func serveLazily(t *testing.T, plan planner) *harness {
	t.Helper()

	return servePart(t, Part{Name: partName, Public: testnet.FreeAddr(t), Plan: plan, Watch: nil}, nil, StartTimeout)
}

func servePart(t *testing.T, part Part, restarts <-chan stack.Restart, startTimeout time.Duration) *harness {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	lazy := &harness{
		clock:  clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		public: part.Public,
		events: make(chan Event, eventsCap),
		cancel: cancel,
		served: make(chan error, 1),
	}

	deps := Deps{
		Listen:       Listen,
		Dial:         Dial,
		Clock:        lazy.clock,
		Idle:         idle,
		StartTimeout: startTimeout,
		Events:       func(event Event) { lazy.events <- event },
	}

	go func() {
		lazy.served <- Serve(ctx, part, deps, restarts)
	}()

	t.Cleanup(func() {
		cancel()

		err, _ := testwait.Receive(t, lazy.served)
		if err != nil {
			t.Error(err)
		}
	})

	lazy.expect(t, Idle)

	return lazy
}

func (lazy *harness) expect(t *testing.T, kind Kind) Event {
	t.Helper()

	event, _ := testwait.Receive(t, lazy.events)
	if event.Kind != kind || event.Name != partName {
		t.Fatalf("event %v, want %s: %s", event, partName, kind)
	}

	return event
}

func (lazy *harness) dial(t *testing.T) net.Conn {
	t.Helper()

	conn, err := Dial(t.Context(), lazy.public)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func echo(t *testing.T, conn net.Conn) {
	t.Helper()

	_, err := io.WriteString(conn, ping)
	if err != nil {
		t.Fatal(err)
	}

	reply := make([]byte, len(ping))

	err = conn.SetReadDeadline(time.Now().Add(testwait.Timeout))
	if err != nil {
		t.Fatal(err)
	}

	_, err = io.ReadFull(conn, reply)
	if err != nil || string(reply) != ping {
		t.Fatalf("reply %q, %v; want %q", reply, err, ping)
	}
}

func closedByPeer(t *testing.T, conn net.Conn) {
	t.Helper()

	err := conn.SetReadDeadline(time.Now().Add(testwait.Timeout))
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.Read(make([]byte, 1))
	if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !isReset(err) {
		t.Fatalf("read = %v, want the connection closed", err)
	}
}

func isReset(err error) bool {
	var opErr *net.OpError

	return errors.As(err, &opErr) && !opErr.Timeout()
}

type echoServer struct {
	listener *net.TCPListener
	address  string
	starts   chan stack.Feed
	stopping chan struct{}
	stopped  chan struct{}
	hold     chan struct{}
}

func newEchoServer(t *testing.T) *echoServer {
	t.Helper()

	listener, _ := testnet.Listen(t)

	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		t.Fatalf("listener %T, want *net.TCPListener", listener)
	}

	return &echoServer{
		listener: tcp,
		address:  listener.Addr().String(),
		starts:   make(chan stack.Feed, eventsCap),
		stopping: make(chan struct{}, eventsCap),
		stopped:  make(chan struct{}, eventsCap),
		hold:     nil,
	}
}

func (s *echoServer) run(ctx context.Context, feed stack.Feed) error {
	s.starts <- feed

	_ = s.listener.SetDeadline(time.Time{})
	stopAccept := context.AfterFunc(ctx, func() { _ = s.listener.SetDeadline(time.Unix(1, 0)) })

	defer stopAccept()

	var conns sync.WaitGroup

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			break
		}

		stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })

		conns.Go(func() {
			defer stopConn()

			_, _ = io.Copy(conn, conn)
			_ = conn.Close()
		})
	}

	conns.Wait()

	s.stopping <- struct{}{}

	if s.hold != nil {
		<-s.hold
	}

	s.stopped <- struct{}{}

	return nil
}

func TestServeStartsOnTheFirstConnectionAndProxies(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	lazy := serveLazily(t, always(server.address, server.run))

	if len(server.starts) != 0 {
		t.Fatal("the part started before any connection")
	}

	first := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, first)

	second := lazy.dial(t)
	echo(t, second)

	if len(server.starts) != 1 {
		t.Errorf("started %d times, want once", len(server.starts))
	}
}

func TestServeStopsAfterIdleAndStartsAgain(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	lazy := serveLazily(t, always(server.address, server.run))

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, conn)

	_ = conn.Close()

	timer := lazy.clock.Next(t, idle)
	if len(server.stopped) != 0 {
		t.Fatal("stopped before the idle period passed")
	}

	timer.Fire()
	testwait.Receive(t, server.stopped)

	if stopped := lazy.expect(t, Idle); stopped.After.String() != idle.String() || stopped.Error != "" {
		t.Errorf("idle event %v, want after=%v and no error", stopped, idle)
	}

	again := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, again)

	if len(server.starts) != 2 {
		t.Errorf("started %d times, want twice", len(server.starts))
	}
}

func TestServeProxiesToTheAddressPlannedForEachStart(t *testing.T) {
	t.Parallel()

	servers := []*echoServer{newEchoServer(t), newEchoServer(t)}
	planned := make(chan Server, len(servers))

	for _, server := range servers {
		planned <- Server{Address: server.address, Run: server.run}
	}

	plan := func(context.Context) (Server, error) { return <-planned, nil }
	lazy := serveLazily(t, plan)

	for _, server := range servers {
		conn := lazy.dial(t)
		lazy.expect(t, Waking)
		echo(t, conn)

		if len(server.starts) != 1 {
			t.Fatalf("the server planned for this start ran %d times, want once", len(server.starts))
		}

		_ = conn.Close()

		lazy.clock.Next(t, idle).Fire()
		lazy.expect(t, Idle)
	}
}

func TestServeReportsAStartThatCannotBePlannedAndPlansTheNext(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	refused := false

	plan := func(context.Context) (Server, error) {
		if !refused {
			refused = true

			return Server{Address: server.address, Run: server.run}, errGaveUp
		}

		return Server{Address: server.address, Run: server.run}, nil
	}
	lazy := serveLazily(t, plan)

	conn := lazy.dial(t)
	lazy.expect(t, Waking)

	if ended := lazy.expect(t, Idle); ended.Error != errGaveUp.Error() {
		t.Errorf("idle event %v, want error=%v", ended, errGaveUp)
	}

	closedByPeer(t, conn)

	again := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, again)
}

func TestServeKeepsRunningWhileAConnectionIsOpen(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	lazy := serveLazily(t, always(server.address, server.run))

	kept := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, kept)

	closing := lazy.dial(t)
	echo(t, closing)
	_ = closing.Close()

	echo(t, kept)
	lazy.clock.NoNext(t)

	_ = kept.Close()

	lazy.clock.Next(t, idle)
}

func TestServeConnectionWhileStoppingWaitsAndStartsAgain(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	server.hold = make(chan struct{})
	lazy := serveLazily(t, always(server.address, server.run))

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, conn)
	_ = conn.Close()

	lazy.clock.Next(t, idle).Fire()
	testwait.Receive(t, server.stopping)

	waiting := lazy.dial(t)

	_, err := io.WriteString(waiting, ping)
	if err != nil {
		t.Fatal(err)
	}

	close(server.hold)
	lazy.expect(t, Idle)
	lazy.expect(t, Waking)

	reply := make([]byte, len(ping))

	_, err = io.ReadFull(waiting, reply)
	if err != nil || string(reply) != ping {
		t.Fatalf("reply %q, %v; want %q", reply, err, ping)
	}
}

func TestServeClosesWaitingConnectionsWhenThePartGivesUp(t *testing.T) {
	t.Parallel()

	starts := make(chan struct{}, eventsCap)
	gaveUp := func(context.Context, stack.Feed) error {
		starts <- struct{}{}

		return errGaveUp
	}
	lazy := serveLazily(t, always(testnet.FreeAddr(t), gaveUp))

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	closedByPeer(t, conn)

	if ended := lazy.expect(t, Idle); ended.Error != errGaveUp.Error() || ended.After != 0 {
		t.Errorf("idle event %v, want error=%v and no idle period", ended, errGaveUp)
	}

	lazy.dial(t)
	lazy.expect(t, Waking)
	lazy.expect(t, Idle)
	testwait.Receive(t, starts)
	testwait.Receive(t, starts)
}

func TestServeClosesAConnectionAfterTheStartTimeout(t *testing.T) {
	t.Parallel()

	const tries = 3

	silent := func(ctx context.Context, _ stack.Feed) error {
		<-ctx.Done()

		return nil
	}
	lazy := servePart(t, Part{
		Name: partName, Public: testnet.FreeAddr(t), Plan: always(testnet.FreeAddr(t), silent), Watch: nil,
	}, nil, tries*retryFloor)

	conn := lazy.dial(t)
	lazy.expect(t, Waking)

	for range tries {
		lazy.clock.Next(t, retryFloor).Fire()
	}

	closedByPeer(t, conn)

	if unreachable := lazy.expect(t, Unreachable); unreachable.Error == "" {
		t.Errorf("unreachable event %v without the error", unreachable)
	}

	lazy.clock.Next(t, idle)
}

func TestServeEndClosesEverything(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	lazy := serveLazily(t, always(server.address, server.run))

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, conn)

	lazy.cancel()

	err, _ := testwait.Receive(t, lazy.served)
	if err != nil {
		t.Fatal(err)
	}

	lazy.served <- err

	testwait.Receive(t, server.stopped)
	closedByPeer(t, conn)

	_, err = Dial(t.Context(), lazy.public)
	if err == nil {
		t.Error("the public port still accepts connections")
	}
}

func TestServePassesRestartsOnlyToARunningPart(t *testing.T) {
	t.Parallel()

	restarts := make(chan stack.Restart)
	server := newEchoServer(t)
	lazy := servePart(t, Part{
		Name: partName, Public: testnet.FreeAddr(t), Plan: always(server.address, server.run), Watch: nil,
	}, restarts, StartTimeout)

	answered := make(chan struct{})
	send(t, restarts, stack.Restart{Name: partName, Done: answered})
	testwait.Closed(t, answered)

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, conn)

	feed, _ := testwait.Receive(t, server.starts)
	forwarded := stack.Restart{Name: partName, Done: make(chan struct{})}
	send(t, restarts, forwarded)

	restart, _ := testwait.Receive(t, feed.Restarts)
	if restart.Done != forwarded.Done {
		t.Error("the restart request was not passed on")
	}
}

func TestServeWatchesOnlyWhileThePartRuns(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	watches := make(chan context.Context, eventsCap)
	changes := make(chan watch.Batch, 1)
	lazy := servePart(t, Part{
		Name: partName, Public: testnet.FreeAddr(t), Plan: always(server.address, server.run),
		Watch: func(ctx context.Context) (<-chan watch.Batch, error) {
			if len(server.starts) != 0 {
				t.Error("the part started before its files were watched")
			}

			watches <- ctx

			return changes, nil
		},
	}, nil, StartTimeout)

	if len(watches) != 0 {
		t.Fatal("watching before any connection")
	}

	conn := lazy.dial(t)
	lazy.expect(t, Waking)
	echo(t, conn)

	watching, _ := testwait.Receive(t, watches)
	feed, _ := testwait.Receive(t, server.starts)

	send(t, changes, watchtest.Batch("app/changed.php"))

	batch, _ := testwait.Receive(t, feed.Changes)
	if len(batch.Paths) != 1 || batch.Paths[0] != "app/changed.php" {
		t.Errorf("batch %v, want app/changed.php", batch.Paths)
	}

	_ = conn.Close()

	lazy.clock.Next(t, idle).Fire()
	lazy.expect(t, Idle)

	if watching.Err() == nil {
		t.Error("still watching while the part is idle")
	}
}

func TestServeReportsAStartWhoseFilesCannotBeWatched(t *testing.T) {
	t.Parallel()

	server := newEchoServer(t)
	lazy := servePart(t, Part{
		Name: partName, Public: testnet.FreeAddr(t), Plan: always(testnet.FreeAddr(t), server.run),
		Watch: func(context.Context) (<-chan watch.Batch, error) { return nil, errGaveUp },
	}, nil, StartTimeout)

	conn := lazy.dial(t)
	lazy.expect(t, Waking)

	if ended := lazy.expect(t, Idle); ended.Error != errGaveUp.Error() || len(server.starts) != 0 {
		t.Errorf("idle event %v after %d starts, want error=%v and none", ended, len(server.starts), errGaveUp)
	}

	closedByPeer(t, conn)
}

func TestRetryAfterGrowsWithTheWait(t *testing.T) {
	t.Parallel()

	for waited, want := range map[time.Duration]time.Duration{
		0:                      retryFloor,
		50 * time.Millisecond:  retryFloor,
		400 * time.Millisecond: 20 * time.Millisecond,
		StartTimeout:           retryCeiling,
	} {
		if got := retryAfter(waited); got != want {
			t.Errorf("after waiting %v the next dial waits %v, want %v", waited, got, want)
		}
	}
}

func send[T any](t *testing.T, values chan<- T, value T) {
	t.Helper()

	select {
	case values <- value:
	case <-time.After(testwait.Timeout):
		t.Fatalf("nothing received %v within %v", value, testwait.Timeout)
	}
}
