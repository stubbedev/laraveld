// Package workspacetest runs workspaces on a process of the test's making.
package workspacetest

import (
	"maps"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/clock/clocktest"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// Now is the time on the clock of Process.
func Now() time.Time { return time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC) }

// Process is a process in dir whose environment is environ, plus a state home
// of its own unless environ names one.
func Process(t *testing.T, dir string, environ map[string]string) workspace.Process {
	t.Helper()

	vars := map[string]string{rundir.StateHomeEnv: t.TempDir()}
	maps.Copy(vars, environ)

	return workspace.Process{
		LookupEnv: func(key string) (string, bool) {
			value, set := vars[key]

			return value, set
		},
		WorkingDir: func() (string, error) { return dir, nil },
		Clock:      clocktest.New(Now()),
	}
}
