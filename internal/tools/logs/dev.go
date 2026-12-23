package logs

import (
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

	lines, err := partLines(dir, names, args)
	if err != nil {
		return mcptool.Result{}, err
	}

	if len(lines) == 0 {
		return mcptool.Text("No matching lines in the dev logs."), nil
	}

	return mcptool.Text(strings.Join(lines, "\n")), nil
}

// partLines are the last matching lines of each named part, prefixed with its
// name when there are several.
func partLines(dir string, names []string, args logsArgs) ([]string, error) {
	var out []string

	for _, name := range names {
		tail, lines, err := rundir.OpenTail(dir, name, allLines)
		if err != nil {
			return nil, fmt.Errorf("read the %s log: %w", name, err)
		}

		err = tail.Close()
		if err != nil {
			return nil, fmt.Errorf("close the %s log: %w", name, err)
		}

		lines = slices.DeleteFunc(lines, func(line string) bool { return !matching(line, args.Search) })

		for _, line := range lastN(lines, args.Limit) {
			if len(names) > 1 {
				line = stack.Prefixed(name, line)
			}

			out = append(out, line)
		}
	}

	return out, nil
}
