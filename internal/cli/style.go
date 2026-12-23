package cli

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	maxTextWidth = 100
	sgrHeading   = "1"
	sgrName      = "36"
	sgrGood      = "32"
	sgrPending   = "33"
	sgrBad       = "31"
	sgrFaint     = "2"
)

// style is how text for one stream looks: how it is coloured, and the width
// it is wrapped to, 0 for no wrapping.
type style struct {
	paint painter
	width int
}

func unstyled() style { return style{paint: uncolored, width: 0} }

func (e *Env) stdoutStyle() style {
	if !e.process.stdoutTerminal {
		return unstyled()
	}

	return e.terminalStyle(e.process.stdoutWidth)
}

func (e *Env) stderrStyle() style {
	if !e.process.stderrTerminal {
		return unstyled()
	}

	return e.terminalStyle(e.process.stderrWidth)
}

func (e *Env) terminalStyle(columns int) style {
	if e.outputMode() != modeStyled {
		return unstyled()
	}

	paint := colored
	if e.process.getenv(noColorEnv) != "" {
		paint = uncolored
	}

	return style{paint: paint, width: min(columns, maxTextWidth)}
}

// terminalWidth is the number of columns of the terminal stream is, 0 when it
// is none or does not say.
func terminalWidth(stream any) int {
	file, isFile := stream.(*os.File)
	if !isFile {
		return 0
	}

	size, err := unix.IoctlGetWinsize(int(file.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0
	}

	return int(size.Col)
}

// wrap breaks each line of text between words so that none is wider than
// width, unless one word is or width is not positive, and indents every line
// after the first.
func wrap(text string, width int, indent string) string {
	lines := strings.Split(text, "\n")

	if width > 0 {
		for i, line := range lines {
			lines[i] = wrapLine(line, width, indent)
		}
	}

	return strings.Join(lines, "\n"+indent)
}

func wrapLine(line string, width int, indent string) string {
	var out strings.Builder

	column := 0

	for word := range strings.FieldsSeq(line) {
		length := textWidth(word)

		switch {
		case column == 0:
		case column+1+length > width:
			out.WriteString("\n" + indent)

			column = 0
		default:
			out.WriteByte(' ')

			column++
		}

		out.WriteString(word)

		column += length
	}

	return out.String()
}
