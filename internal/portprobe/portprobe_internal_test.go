package portprobe

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"github.com/stubbedev/laraveld/internal/serve"
)

const (
	probesWhileForking = 300
	forkers            = 4
)

func listen(t *testing.T, port int) error {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(t.Context(), network,
		net.JoinHostPort(serve.DefaultHost, strconv.Itoa(port)))
	if err != nil {
		return err //nolint:wrapcheck // the test reports the port
	}

	return listener.Close() //nolint:wrapcheck // the test reports the port
}

func TestProbeOfAnyPortReturnsAFreePort(t *testing.T) {
	t.Parallel()

	port, err := Probe(t.Context(), serve.DefaultHost, AnyPort)
	if err != nil {
		t.Fatal(err)
	}

	err = listen(t, port)
	if err != nil {
		t.Fatalf("listen on the probed port %d: %v", port, err)
	}
}

func TestProbeOfATakenPortFailsWithAddressInUse(t *testing.T) {
	t.Parallel()

	listener, err := new(net.ListenConfig).Listen(t.Context(), network,
		net.JoinHostPort(serve.DefaultHost, strconv.Itoa(AnyPort)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	port := int(netip.MustParseAddrPort(listener.Addr().String()).Port())

	_, err = Probe(t.Context(), serve.DefaultHost, port)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("probe of the taken port %d: %v, want %v", port, err, syscall.EADDRINUSE)
	}
}

func TestProbedPortIsFreeWhileProcessesStart(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	missing := filepath.Join(t.TempDir(), "missing")

	var forks sync.WaitGroup

	for range forkers {
		forks.Go(func() {
			for ctx.Err() == nil {
				_, _ = os.StartProcess(missing, []string{missing}, new(os.ProcAttr))
			}
		})
	}

	t.Cleanup(func() {
		cancel()
		forks.Wait()
	})

	for range probesWhileForking {
		port, err := Probe(t.Context(), serve.DefaultHost, AnyPort)
		if err != nil {
			t.Fatal(err)
		}

		err = listen(t, port)
		if err != nil {
			t.Fatalf("listen on the probed port %d: %v", port, err)
		}
	}
}
