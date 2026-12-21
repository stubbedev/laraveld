package portprobe_test

import (
	"errors"
	"net/netip"
	"syscall"
	"testing"

	"github.com/stubbedev/laraveld/internal/portprobe"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/testnet"
)

func TestProbeOfAnyPortReturnsThePortTheKernelPicked(t *testing.T) {
	t.Parallel()

	port, err := portprobe.Probe(t.Context(), serve.DefaultHost, portprobe.AnyPort)
	if err != nil {
		t.Fatal(err)
	}

	if port == portprobe.AnyPort {
		t.Fatalf("probe of any port returned %d", port)
	}
}

func TestProbeOfATakenPortFailsWithAddressInUse(t *testing.T) {
	t.Parallel()

	listener := testnet.ListenEphemeral(t)
	port := int(netip.MustParseAddrPort(listener.Addr().String()).Port())

	_, err := portprobe.Probe(t.Context(), serve.DefaultHost, port)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("probe of the taken port %d: %v, want %v", port, err, syscall.EADDRINUSE)
	}
}
