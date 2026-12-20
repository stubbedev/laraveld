// Package portprobe learns whether a TCP port is free by listening on it and
// closing the listener at once.
package portprobe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
)

// AnyPort asks Probe for a port the kernel picks.
const AnyPort = 0

const network = "tcp"

var errNotTCP = errors.New("is not a TCP address")

// Probe listens on port of host, closes the listener, and returns the port it
// listened on: port itself, or the one the kernel picked for AnyPort. The
// listener is open only while syscall.ForkLock is held for reading, so no
// child process forked meanwhile holds a copy of the socket, which would keep
// the port bound after Probe returns, until the child's exec had released it.
func Probe(ctx context.Context, host string, port int) (int, error) {
	address := net.JoinHostPort(host, strconv.Itoa(port))

	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	listener, err := new(net.ListenConfig).Listen(ctx, network, address)
	if err != nil {
		return 0, fmt.Errorf("listen on %s: %w", address, err)
	}

	bound, isTCP := listener.Addr().(*net.TCPAddr)

	err = listener.Close()
	if err != nil {
		return 0, fmt.Errorf("release the probe of %s: %w", address, err)
	}

	if !isTCP {
		return 0, fmt.Errorf("probe of %s: %s %w", address, listener.Addr(), errNotTCP)
	}

	return bound.Port, nil
}
