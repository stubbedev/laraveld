package portprobe_test

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stubbedev/laraveld/internal/portprobe"
)

const (
	freshProcesses     = 60
	probesWhileForking = 100
	forkers            = 4
	probedPort         = 19999
	freshProcessEnv    = "LARAVELD_TEST_PORTPROBE_FRESH_PROCESS"
)

// Package os forks without syscall.ForkLock only on the first process start,
// so the probes run in processes that have started none.
func TestProbedPortIsFreeWhileProcessesStart(t *testing.T) {
	t.Parallel()

	if os.Getenv(freshProcessEnv) != "" {
		probeWhileProcessesStart(t)

		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	var processes sync.WaitGroup

	for range freshProcesses {
		processes.Go(func() {
			//nolint:gosec // G204: the test runs its own binary
			cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$")
			cmd.Env = append(cmd.Environ(), freshProcessEnv+"=1")

			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("probe in a fresh process: %v\n%s", err, out)
			}
		})
	}

	processes.Wait()
}

func probeWhileProcessesStart(t *testing.T) {
	t.Helper()

	host := ownLoopbackHost()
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
		_, err := portprobe.Probe(t.Context(), host, probedPort)
		if err != nil {
			t.Fatalf("probe the port the previous probe released: %v", err)
		}
	}
}

// Linux answers on all of 127.0.0.0/8, so an address made of the pid keeps
// every other process of the machine off the port between two probes.
func ownLoopbackHost() string {
	pid := os.Getpid()

	//nolint:gosec // G115: each byte takes its own bits of the pid
	return netip.AddrFrom4([4]byte{127, byte(pid>>16) | 1<<7, byte(pid >> 8), byte(pid)}).String()
}
