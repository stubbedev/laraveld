package telemetry

import (
	"reflect"
	"strings"
	"testing"
)

func TestOutlineKeepsWhatIsShort(t *testing.T) {
	t.Parallel()

	got := outline(map[string]any{
		"uri": "/login", "status": 200, "headers": map[string]any{"host": "a", "accept": "b"},
		"tags": []any{"one"}, "sql": strings.Repeat("é", maxOutlined),
	})

	want := map[string]any{
		"uri": "/login", "status": 200, "headers": "{2 fields}",
		"tags": "[1 items]", "sql": strings.Repeat("é", maxOutlined/2) + "…",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("outline = %v, want %v", got, want)
	}

	if text := outline("not JSON"); text != "not JSON" {
		t.Errorf("outline of a text = %v", text)
	}
}
