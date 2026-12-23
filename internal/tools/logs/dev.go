package logs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/stack"
)

// allLines has rundir.OpenTail return every line it kept.
const allLines = -1

// devLog tails the output of the laraveld parts that keep their state in dir.
func devLog(dir string, args logsArgs) (mcptool.Result, error) {
	names, err := rundir.LogNames(dir)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("list the logs in %s: %w", dir, err)
	}

	if len(names) == 0 {
		return mcptool.Text("No dev logs: nothing ever ran for this app."), nil
	}

	if name := args.Name; name != "" {
		if !slices.Contains(names, name) {
			return mcptool.Refusal(
				"Refused: no dev log named " + strconv.Quote(name) + " (have: " + strings.Join(names, ", ") + ").",
			), nil
		}

		names = []string{name}
	}

	return devPage(dir, names, args)
}

// devPosition is where a page of the dev logs ends, for each part it reads.
type devPosition map[string]partPosition

// partPosition ends a page before line Before of a part's log. Digest is that
// of the lines above it, which change when the log drops its oldest lines.
type partPosition struct {
	Before uint64 `json:"before"`
	Digest string `json:"digest"`
}

func positionIn(lines []string, before uint64) partPosition {
	sum := sha256.Sum256([]byte(strings.Join(lines[:before], "\n")))

	return partPosition{Before: before, Digest: hex.EncodeToString(sum[:digestBytes])}
}

const digestBytes = 6

// devLine is a line of a part's log and its place in it.
type devLine struct {
	part string
	text string
	at   uint64
}

var errDevLogMoved = errors.New("dropped old lines since the last page; leave the cursor out to start over")

// devPart is a part's log as one page reads it: the lines kept, of which the
// page is about those above end.
type devPart struct {
	name  string
	lines []string
	end   uint64
}

// openParts reads the logs of names, each up to where resumed ended it. A nil
// resumed is the first page.
func openParts(dir string, names []string, resumed devPosition) ([]devPart, error) {
	parts := make([]devPart, len(names))

	for index, name := range names {
		lines, err := keptLines(dir, name)
		if err != nil {
			return nil, err
		}

		parts[index] = devPart{name: name, lines: lines, end: uint64(len(lines))}

		if resumed == nil {
			continue
		}

		// A part that started since has no lines on the pages of the others.
		position, begun := resumed[name]
		if !begun {
			position = positionIn(lines, 0)
		}

		if position.Before > uint64(len(lines)) || positionIn(lines, position.Before) != position {
			return nil, fmt.Errorf("the %s log %w", name, errDevLogMoved)
		}

		parts[index].end = position.Before
	}

	return parts, nil
}

// devPage shows the last matching lines of each named part, each prefixed with
// the part's name when there are several.
func devPage(dir string, names []string, args logsArgs) (mcptool.Result, error) {
	resumed, err := mcptool.Resume[devPosition](args.Paging, nil)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the dev logs: %w", err)
	}

	parts, err := openParts(dir, names, resumed)
	if err != nil {
		return mcptool.Result{}, err
	}

	var (
		shown []devLine
		more  bool
	)

	// Backwards, as a page's rows go from the newest line.
	for _, part := range slices.Backward(parts) {
		found := part.matching(args.Search)
		page := found[:min(len(found), args.Limit)]
		more = more || len(page) < len(found)

		shown = append(shown, page...)
	}

	return mcptool.Paged(args.Paging, mcptool.Page[devLine]{
		Rows: shown, More: more,
		After: func(count uint64) any { return positionAfter(parts, shown[:count]) },
		Answer: func(rows []devLine) mcptool.Result {
			if len(parts) == 1 {
				return devLines(rows, func(line devLine) string { return line.text })
			}

			return devLines(rows, func(line devLine) string { return stack.Prefixed(line.part, line.text) })
		},
	}), nil
}

// positionAfter is where the page after one that showed the lines shown ends.
func positionAfter(parts []devPart, shown []devLine) devPosition {
	oldest := map[string]uint64{}
	for _, line := range shown {
		oldest[line.part] = line.at
	}

	after := devPosition{}

	for _, part := range parts {
		end, isShown := oldest[part.name]
		if !isShown {
			end = part.end
		}

		after[part.name] = positionIn(part.lines, end)
	}

	return after
}

// devLines writes rows, which go from the newest line, oldest first.
func devLines(rows []devLine, write func(devLine) string) mcptool.Result {
	if len(rows) == 0 {
		return mcptool.Text("No matching lines in the dev logs.")
	}

	lines := make([]string, 0, len(rows))
	for _, row := range slices.Backward(rows) {
		lines = append(lines, write(row))
	}

	return mcptool.Text(strings.Join(lines, "\n"))
}

// matching are the lines of the page's stretch of p that contain search, the
// newest first.
func (p devPart) matching(search string) []devLine {
	var found []devLine

	for end := p.end; end > 0; end-- {
		if text := p.lines[end-1]; matching(text, search) {
			found = append(found, devLine{part: p.name, text: text, at: end - 1})
		}
	}

	return found
}

// keptLines are the lines the log of the part name still holds.
func keptLines(dir, name string) ([]string, error) {
	tail, lines, err := rundir.OpenTail(dir, name, allLines)
	if err != nil {
		return nil, fmt.Errorf("read the %s log: %w", name, err)
	}

	err = tail.Close()
	if err != nil {
		return nil, fmt.Errorf("close the %s log: %w", name, err)
	}

	return lines, nil
}
