package logs

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/mcptool"
)

// filePosition is where a page of a log file ends: the entries before byte End
// of File follow it.
type filePosition struct {
	File string `json:"file"`
	End  uint64 `json:"end"`
}

// endOfFile is the End of a position after everything written.
const endOfFile uint64 = math.MaxUint64

// window is a stretch of a log file that starts at byte start.
type window struct {
	file  string
	start uint64
	text  string
}

var errLogShrunk = errors.New("the log was emptied or replaced since the last page; leave the cursor out to start over")

// readWindow reads up to maxLogTail bytes that end at position.
func readWindow(position filePosition) (window, error) {
	none := window{file: position.File, start: 0, text: ""}

	file, err := os.Open(position.File)
	if err != nil {
		return none, fmt.Errorf("opening log: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return none, fmt.Errorf("reading log size: %w", err)
	}

	size := uint64(info.Size()) //nolint:gosec // G115: no file has a negative size

	end := position.End
	if end == endOfFile {
		end = size
	}

	if end > size {
		return none, fmt.Errorf("read %s: %w", position.File, errLogShrunk)
	}

	start := end - min(end, maxLogTail)

	//nolint:gosec // G115: the file's size bounds both
	data, err := io.ReadAll(io.NewSectionReader(file, int64(start), int64(end-start)))
	if err != nil {
		return none, fmt.Errorf("reading log tail: %w", err)
	}

	return window{file: position.File, start: start, text: string(data)}, nil
}

// lines are the lines of w as entries, without the rest of one that starts
// before w.
func (w window) lines() []logEntry {
	var entries []logEntry

	var next uint64

	for line := range strings.Lines(w.text) {
		start := next
		next += uint64(len(line))

		if text := strings.TrimSpace(line); text != "" && (start > 0 || w.start == 0) {
			entries = append(entries, logEntry{Timestamp: "", Level: "", Channel: "", Message: text, offset: start})
		}
	}

	return entries
}

// resumeAt is the position after everything entries, all those of w, hold.
func (w window) resumeAt(entries []logEntry) filePosition {
	if len(entries) == 0 {
		return filePosition{File: w.file, End: w.start}
	}

	return filePosition{File: w.file, End: w.start + entries[0].offset}
}

// page shows the newest of entries, all those of w, that keep accepts. Answer
// gets them oldest first. The pages after it go back to the start of the file.
func (w window) page(
	args logsArgs,
	entries []logEntry,
	keep func(logEntry) bool,
	answer func([]logEntry) mcptool.Result,
) mcptool.Result {
	end := filePosition{File: w.file, End: 0}
	if w.start > 0 {
		end = w.resumeAt(entries)
	}

	var kept []logEntry

	for _, entry := range slices.Backward(entries) {
		if keep(entry) {
			kept = append(kept, entry)
		}
	}

	shown := kept[:min(len(kept), args.Limit)]

	return mcptool.Paged(args.Paging, mcptool.Page[logEntry]{
		Rows: shown,
		More: len(shown) < len(kept) || end.End > 0,
		After: func(count uint64) any {
			if count == uint64(len(kept)) {
				return end
			}

			return w.resumeAt(shown[count-1:])
		},
		Answer: func(rows []logEntry) mcptool.Result {
			if len(rows) == 0 {
				return mcptool.Text(fmt.Sprintf("No matching log entries in the %d kB of %s read.",
					len(w.text)/bytesPerKB, filepath.Base(w.file)))
			}

			oldestFirst := slices.Clone(rows)
			slices.Reverse(oldestFirst)

			return answer(oldestFirst)
		},
	})
}

const bytesPerKB = 1000
