package logs

import "slices"

// level is how severe a log entry is, by its PSR-3 name.
type level string

const (
	levelDebug level = "debug"
	levelError level = "error"
)

// levels are the PSR-3 levels from the least to the most severe.
func levels() []level {
	return []level{levelDebug, "info", "notice", "warning", levelError, "critical", "alert", "emergency"}
}

// Values are the levels the tool filters by.
func (level) Values() []string {
	names := make([]string, len(levels()))
	for i, name := range levels() {
		names[i] = string(name)
	}

	return names
}

// admits reports whether an entry of level other is at least as severe as l.
// An entry without a known level is admitted by the lowest one only.
func (l level) admits(other string) bool {
	return slices.Index(levels(), level(other)) >= slices.Index(levels(), l) || l == levelDebug
}
