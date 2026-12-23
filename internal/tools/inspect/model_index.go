package inspect

import (
	"sync"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/watch"
)

// modelIndex finds the models of an app and, once asked again about the same
// one, keeps them until its sources change. Tracking a large app takes
// thousands of the user's file watches, which a single call is not worth. It
// tracks one app at a time, for as long as the process runs.
type modelIndex struct {
	mu   sync.Mutex
	root string
	// sources is nil until the second call, and when they cannot be tracked.
	sources     *watch.Tracker
	untrackable bool
	models      []laravel.Model
}

// find is the models of proj. The caller must not change them.
func (m *modelIndex) find(proj *laravel.Project) []laravel.Model {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.root != proj.Root() {
		m.stop()
		m.root, m.untrackable = proj.Root(), false

		return proj.Models().Models
	}

	if m.sources != nil {
		changed, err := m.sources.Changed()
		if err == nil && !changed {
			return m.models
		}

		if err != nil {
			m.stop()
		}
	}

	// Tracking starts before the scan, so no change falls between them.
	if m.sources == nil && !m.untrackable {
		sources, err := watch.Track(proj.Root(), laravel.ModelDirs(), laravel.ModelSkippedDirs())
		m.sources, m.untrackable = sources, err != nil
	}

	scan := proj.Models()
	if scan.Linked {
		m.stop()
		m.untrackable = true
	}

	m.models = scan.Models

	return scan.Models
}

func (m *modelIndex) stop() {
	if m.sources != nil {
		_ = m.sources.Close()
	}

	m.sources, m.models = nil, nil
}
