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

func TestParseLogEntriesReadsWhatMonologWrites(t *testing.T) {
	t.Parallel()

	none := logEntry{Timestamp: "", Level: "", Channel: "", Message: "", offset: 0}

	for line, want := range map[string]logEntry{
		"[2026-03-04T05:06:07.123456+00:00] production.INFO: a: b.c": {
			Timestamp: "2026-03-04T05:06:07.123456+00:00", Level: "info", Channel: "production", Message: "a: b.c", offset: 0,
		},
		"[2026-03-04 05:06:07] no level": {
			Timestamp: "", Level: "", Channel: "", Message: "[2026-03-04 05:06:07] no level", offset: 0,
		},
		"[stacktrace]":             none,
		"[2026-03-04] local.INFO:": none,
	} {
		entries := parseLogEntries(line)
		if want == none {
			if len(entries) != 0 {
				t.Errorf("%q starts an entry: %+v", line, entries)
			}

			continue
		}

		if len(entries) != 1 || entries[0] != want {
			t.Errorf("%q = %+v, want %+v", line, entries, want)
		}
	}
}
