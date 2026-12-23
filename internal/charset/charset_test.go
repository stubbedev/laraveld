package charset_test

import (
	"testing"

	"github.com/stubbedev/laraveld/internal/charset"
)

func TestOnlyWordCharacters(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]bool{
		"failed_jobs": true, "Az09_": true, "": false, "a-b": false, "a b": false, "é": false, "a\n": false, "\xff": false,
	} {
		if got := charset.Only(text, charset.Word); got != want {
			t.Errorf("Only(%q, Word) = %v, want %v", text, got, want)
		}
	}
}
