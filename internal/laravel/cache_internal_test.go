package laravel

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/testfs"
)

func TestLoadCachedSeesAChangeWithinOneClockTick(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.php")
	cache := NewCache()
	parsed := 0

	read := func(content string, modified time.Time) string {
		testfs.Write(t, path, content)

		err := os.Chtimes(path, modified, modified)
		if err != nil {
			t.Fatal(err)
		}

		got, err := loadCached(cache, path, func(raw []byte) (string, error) {
			parsed++

			return string(raw), nil
		})
		if err != nil {
			t.Fatal(err)
		}

		return got
	}

	tick := time.Now().Truncate(time.Second)
	if first, second := read("a", tick), read("b", tick); first != "a" || second != "b" {
		t.Errorf("read %q, then %q after a change in the same tick", first, second)
	}

	parsed = 0
	settledTime := tick.Add(-time.Hour)

	read("c", settledTime)
	read("c", settledTime)

	if parsed != 1 {
		t.Errorf("an unchanged file is parsed %d times, want once", parsed)
	}
}
