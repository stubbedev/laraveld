package logs

import (
	"strings"
	"testing"
)

func TestParseLogEntries(t *testing.T) {
	t.Parallel()

	raw := "[2024-01-02 15:04:05] local.INFO: started\n" +
		"[2024-01-02 15:04:06] local.ERROR: boom\n" +
		"#0 /app/foo.php(10): bar()\n" +
		"#1 {main}\n" +
		"[2024-01-02 15:04:07] local.WARNING: careful\n"

	entries := parseLogEntries(raw)
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}

	if entries[1].Level != "error" {
		t.Errorf("entry 1 level = %q, want error", entries[1].Level)
	}

	if entries[1].Channel != "local" {
		t.Errorf("entry 1 channel = %q, want local", entries[1].Channel)
	}

	if got := entries[1].Message; got == "boom" || len(got) <= len("boom") {
		t.Errorf("entry 1 message should include stack trace, got %q", got)
	}
}

func TestLevelAdmitsAsSevereOrWorse(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		least level
		entry string
		want  bool
	}{
		{least: levelDebug, entry: "info", want: true},
		{least: levelDebug, entry: "", want: true},
		{least: levelError, entry: "critical", want: true},
		{least: levelError, entry: "error", want: true},
		{least: levelError, entry: "warning", want: false},
		{least: levelError, entry: "", want: false},
	} {
		if got := test.least.admits(test.entry); got != test.want {
			t.Errorf("%s admits %q = %v, want %v", test.least, test.entry, got, test.want)
		}
	}
}

func TestShortenedEntrySaysWhatItLeavesOut(t *testing.T) {
	t.Parallel()

	for message, want := range map[string]string{
		"short":                               "short",
		"one\ntwo\nthree":                     "one (+2 lines)",
		strings.Repeat("é", maxListedMessage): strings.Repeat("é", maxListedMessage/2) + "…",
	} {
		entry := logEntry{Timestamp: "", Level: "", Channel: "", Message: message, offset: 0}
		if got := entry.shortened().Message; got != want {
			t.Errorf("shortened %.20q = %q, want %q", message, got, want)
		}
	}
}
