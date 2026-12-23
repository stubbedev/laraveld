package cli

import (
	"strings"
	"testing"
)

const narrowTerminal = 60

func TestHelpWrapsToTheTerminal(t *testing.T) {
	t.Parallel()

	process := testHost(t, false, map[string]string{noColorEnv: "1"}, new(fakeServer).serve)
	process.stdoutTerminal = true
	process.stdoutWidth = narrowTerminal

	got := runWith(t, process, statusName, "--help")
	prose, _, _ := strings.Cut(got.stdout, "\nUsage:")

	for line := range strings.SplitSeq(prose, "\n") {
		if textWidth(line) > narrowTerminal {
			t.Errorf("line of %d columns on a terminal of %d: %q", textWidth(line), narrowTerminal, line)
		}
	}

	if unwrapped := runFake(t, statusName, "--help").stdout; strings.Join(strings.Fields(got.stdout), " ") !=
		strings.Join(strings.Fields(unwrapped), " ") {
		t.Errorf("wrapping changed the words of the help:\n%s", got.stdout)
	}
}

func TestHelpListsEveryCommandOnce(t *testing.T) {
	t.Parallel()

	got := runFake(t, "--help").stdout

	for _, cmd := range newRootCmd(newEnv(testHost(t, false, nil, new(fakeServer).serve))).Commands() {
		want := 0
		if cmd.IsAvailableCommand() {
			want = 1
		}

		if count := strings.Count(got, "\n  "+cmd.Name()+" "); count != want {
			t.Errorf("help lists %s %d times, want %d", cmd.Name(), count, want)
		}
	}
}

func TestHelpColoursOnlyATerminal(t *testing.T) {
	t.Parallel()

	process := testHost(t, false, nil, new(fakeServer).serve)
	process.stdoutTerminal = true

	if got := runWith(t, process, "--help").stdout; !strings.Contains(got, "\x1b[") {
		t.Errorf("no colour on a terminal: %q", got)
	}

	if got := runFake(t, "--help").stdout; strings.Contains(got, "\x1b[") {
		t.Errorf("colour without a terminal: %q", got)
	}
}
