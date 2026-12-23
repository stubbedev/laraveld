package watch

import (
	"errors"
	"fmt"

	"github.com/stubbedev/fsd"
)

// Tracker tells on request whether files changed. In between it costs no work:
// the system queues the changes, or on macOS FSEvents delivers them.
type Tracker struct {
	root    string
	watcher *fsd.Watcher
}

// Track starts tracking what is below the directories dirs of root, whether
// they exist yet or not, except below directories named one of skipped.
func Track(root string, dirs, skipped []string) (*Tracker, error) {
	paths := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		paths = append(paths, fsd.Literal(dir)+"/**")
	}

	excludes := make([]string, 0, len(skipped))
	for _, name := range skipped {
		excludes = append(excludes, "**/"+fsd.Literal(name)+"/**")
	}

	watcher, err := fsd.New(
		fsd.WithBaseDir(root), fsd.WithPaths(paths...), fsd.WithExclude(excludes...),
		fsd.WithDebounce(0), fsd.WithFlushOnly(),
	)
	if err != nil {
		return nil, watchError("start tracking", root, err)
	}

	return &Tracker{root: root, watcher: watcher}, nil
}

// Changed reports whether anything changed since the last call, or since Track
// before the first. A change just made is included, except on macOS, where
// FSEvents may take a few milliseconds to report it.
func (t *Tracker) Changed() (bool, error) {
	changed := false

	err := t.watcher.Flush(func(fsd.Event) { changed = true })
	if err != nil {
		return false, watchError("read the changes below", t.root, err)
	}

	select {
	case err = <-t.watcher.Errors():
	default:
	}

	// More changed than the queue holds.
	if errors.Is(err, fsd.ErrOverflow) {
		return true, nil
	}

	if err != nil {
		return false, watchError("track", t.root, err)
	}

	return changed, nil
}

// Close stops tracking.
func (t *Tracker) Close() error {
	err := t.watcher.Close()
	if err != nil {
		return fmt.Errorf("watch: stop tracking %s: %w", t.root, err)
	}

	return nil
}
