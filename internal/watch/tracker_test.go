package watch_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/watch"
)

// changedSoon is whether tracker reports a change, allowing for the delay of
// FSEvents.
func changedSoon(t *testing.T, tracker *watch.Tracker) bool {
	t.Helper()

	for deadline := time.Now().Add(300 * time.Millisecond); ; time.Sleep(5 * time.Millisecond) {
		changed, err := tracker.Changed()
		if err != nil {
			t.Fatal(err)
		}

		if changed || time.Now().After(deadline) {
			return changed
		}
	}
}

func TestTrackerReportsEveryKindOfChangeOnce(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	inApp := func(names ...string) string { return filepath.Join(append([]string{root, "app"}, names...)...) }

	testfs.Mkdir(t, inApp("Models"))
	testfs.Mkdir(t, inApp("vendor"))
	testfs.Write(t, inApp("Models", "User.php"), "<?php")

	tracker, err := watch.Track(root, []string{"app", "src"}, []string{"vendor"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tracker.Close() })

	write := func(path string) func() error {
		return func() error { return os.WriteFile(path, nil, 0o600) }
	}
	inSrc := filepath.Join(root, "src", "Models")

	for _, step := range []struct {
		name   string
		change func() error
		want   bool
	}{
		{name: "nothing", change: func() error { return nil }, want: false},
		{name: "edit", change: write(inApp("Models", "User.php")), want: true},
		{name: "skipped", change: write(inApp("vendor", "a.php")), want: false},
		{name: "outside", change: write(filepath.Join(root, "a")), want: false},
		{name: "move", change: func() error { return os.Rename(inApp("Models"), inApp("Domain")) }, want: true},
		{name: "edit after it", change: write(inApp("Domain", "User.php")), want: true},
		{name: "delete", change: func() error { return os.Remove(inApp("Domain", "User.php")) }, want: true},
		{name: "new root", change: func() error { return os.MkdirAll(inSrc, 0o700) }, want: true},
		{name: "file in it", change: write(filepath.Join(inSrc, "A.php")), want: true},
	} {
		err := step.change()
		if err != nil {
			t.Fatal(err)
		}

		if got := changedSoon(t, tracker); got != step.want {
			t.Errorf("changed after %s = %v, want %v", step.name, got, step.want)
		}
	}
}
