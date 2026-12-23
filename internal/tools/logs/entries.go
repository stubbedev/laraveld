package logs

import (
	"fmt"
	"regexp"
	"strings"
)

// logEntryStart matches the start of a Laravel/Monolog line:
// "[2024-01-02 15:04:05] local.ERROR: message".
var logEntryStart = regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}`)

// maxLogTail caps how many bytes of a log file one page looks through.
const maxLogTail = 2 << 20

type logEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Channel   string `json:"channel"`
	Message   string `json:"message"`

	// offset is where the entry starts in the text it was parsed from.
	offset int
}

var headerRe = regexp.MustCompile(`^\[([^\]]+)\]\s+([^.]+)\.(\w+):\s?(.*)$`)

// parseLogHeader splits an entry's first line into its fields and the start of
// its message; a line that doesn't match the header shape is all message.
func parseLogHeader(line string) (logEntry, string) {
	match := headerRe.FindStringSubmatch(line)
	if match == nil {
		return logEntry{Timestamp: "", Level: "", Channel: "", Message: "", offset: 0}, line
	}

	return logEntry{
		Timestamp: match[1],
		Level:     strings.ToLower(match[3]),
		Channel:   match[2],
		Message:   "",
		offset:    0,
	}, match[4]
}

// parseLogEntries splits raw Laravel log text into entries (header line + any
// following stack-trace lines), most recent last.
func parseLogEntries(raw string) []logEntry {
	var (
		entries []logEntry
		cur     *logEntry
		msg     strings.Builder // cur's message; traces run to thousands of lines
	)

	flush := func() {
		if cur != nil {
			cur.Message = strings.TrimRight(msg.String(), "\n")
			entries = append(entries, *cur)
			cur = nil
		}
	}

	next := 0

	for line := range strings.Lines(raw) {
		start := next
		next += len(line)

		line = strings.TrimSuffix(line, "\n")
		if logEntryStart.MatchString(line) {
			flush()

			entry, first := parseLogHeader(line)
			entry.offset = start

			msg.Reset()
			msg.WriteString(first)

			cur = &entry

			continue
		}

		if cur != nil {
			msg.WriteByte('\n')
			msg.WriteString(line)
		}
	}

	flush()

	return entries
}

// maxListedMessage is how much of an entry's first line a listing shows: enough
// for an exception with the file it was thrown in.
const maxListedMessage = 500

// shortened is e as a listing shows it: the start of its message and how much
// is left out.
func (e logEntry) shortened() logEntry {
	first, rest, _ := strings.Cut(e.Message, "\n")

	if len(first) > maxListedMessage {
		first = strings.ToValidUTF8(first[:maxListedMessage], "") + "…"
	}

	if rest != "" {
		first += fmt.Sprintf(" (+%d lines)", strings.Count(rest, "\n")+1)
	}

	e.Message = first

	return e
}

// matching reports whether text contains search, whatever the case. Every text
// contains the empty search.
func matching(text, search string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(search))
}
