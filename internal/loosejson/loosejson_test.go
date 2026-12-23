package loosejson_test

import (
	"testing"

	"github.com/stubbedev/laraveld/internal/loosejson"
)

func TestDecode(t *testing.T) {
	t.Parallel()

	if m, ok := loosejson.Decode(`{"a":1}`).(map[string]any); !ok || m["a"] != float64(1) {
		t.Fatalf("json object not decoded: %v", loosejson.Decode(`{"a":1}`))
	}

	if loosejson.Decode("plain text") != "plain text" {
		t.Fatal("plain string should pass through")
	}
}
