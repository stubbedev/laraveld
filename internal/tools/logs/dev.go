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

	var out []string

	for _, name := range names {
		tail, lines, err := rundir.OpenTail(dir, name, args.Limit)
		if err != nil {
			return mcptool.Result{}, fmt.Errorf("read the %s log: %w", name, err)
		}

		err = tail.Close()
		if err != nil {
			return mcptool.Result{}, fmt.Errorf("close the %s log: %w", name, err)
		}

		for _, line := range lines {
			if len(names) > 1 {
				line = stack.Prefixed(name, line)
			}

			out = append(out, line)
		}
	}

	return mcptool.Text(strings.Join(out, "\n")), nil
}
