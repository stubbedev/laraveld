package inspect

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/testfs"
)

func modelSource(table string) string {
	return `<?php namespace App\Models; class Post extends \Illuminate\Database\Eloquent\Model { ` +
		`protected $table = '` + table + `'; }`
}

func TestModelIndexFollowsTheSources(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{"app/Models/Post.php": modelSource("first")})
	path := proj.Path("app/Models/Post.php")

	var index modelIndex
	t.Cleanup(index.stop)

	// tables waits for want, as FSEvents reports a change with a delay.
	tables := func(want string) string {
		var got string

		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			got = ""
			if found := index.find(proj); len(found) > 0 {
				got = found[0].Table + found[0].Factory + ";"
			}

			if got == want {
				break
			}
		}

		return got
	}

	for _, step := range []struct {
		change func()
		want   string
	}{
		{change: func() {}, want: "first;"},
		{change: func() {}, want: "first;"},
		{change: func() { testfs.Write(t, path, modelSource("other")) }, want: "other;"},
		{change: func() {
			testfs.Mkdir(t, proj.Path("database/factories"))
			testfs.Write(t, proj.Path("database/factories/PostFactory.php"), "<?php")
		}, want: "otherdatabase/factories/PostFactory.php;"},
		{change: func() {
			err := os.RemoveAll(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
		}, want: ""},
	} {
		step.change()

		if got := tables(step.want); got != step.want {
			t.Fatalf("models = %q, want %q", got, step.want)
		}
	}

	if index.sources == nil {
		t.Error("the sources of an app asked about again are not tracked")
	}
}

func TestModelIndexFollowsALinkedSource(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{"app/Models/.keep": ""})
	target := filepath.Join(t.TempDir(), "Post.php")

	testfs.Write(t, target, modelSource("first"))

	err := os.Symlink(target, proj.Path("app/Models/Post.php"))
	if err != nil {
		t.Fatal(err)
	}

	var index modelIndex
	t.Cleanup(index.stop)

	for _, table := range []string{"first", "second", "third"} {
		testfs.Write(t, target, modelSource(table))

		found := index.find(proj)
		if len(found) != 1 || found[0].Table != table {
			t.Fatalf("models = %+v, want the table %s", found, table)
		}
	}
}
