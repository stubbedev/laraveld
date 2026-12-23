package telemetry

import "testing"

// slowQueryTimeKey is the query entry field isSlowQuery reads the duration from.
const slowQueryTimeKey = "time"

func TestIsSlowQuery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		content any
		want    bool
	}{
		{map[string]any{"slow": true}, true},
		{map[string]any{slowQueryTimeKey: float64(150)}, true},
		{map[string]any{slowQueryTimeKey: float64(50)}, false},
		{map[string]any{slowQueryTimeKey: "120.5"}, true},
		{map[string]any{slowQueryTimeKey: "10"}, false},
		{map[string]any{}, false},
		{"not a map", false},
	}
	for i, c := range cases {
		if got := isSlowQuery(c.content); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
}
