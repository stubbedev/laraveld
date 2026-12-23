package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	runCommands     = "run"
	controlCommands = "control"
	setupCommands   = "setup"
	flagIndent      = "      "
)

func commandGroups() []*cobra.Group {
	return []*cobra.Group{
		{ID: runCommands, Title: "Run the app"},
		{ID: controlCommands, Title: "Control what runs"},
		{ID: setupCommands, Title: "Configure and integrate"},
	}
}

func addGrouped(root *cobra.Command, group string, commands ...*cobra.Command) {
	for _, cmd := range commands {
		cmd.GroupID = group
	}

	root.AddCommand(commands...)
}

type helpWriter struct {
	style

	out strings.Builder
}

func newHelpWriter(look style) *helpWriter { return &helpWriter{style: look, out: strings.Builder{}} }

func writeHelp(dst io.Writer, cmd *cobra.Command, look style) error {
	help := newHelpWriter(look)
	help.out.WriteString(wrap(strings.TrimSpace(longOf(cmd)), look.width, "") + "\n")

	help.usage(cmd)

	if cmd.Example != "" {
		help.section("Examples", cmd.Example)
	}

	help.commands(cmd)
	help.flags("Flags", cmd.LocalFlags())
	help.flags("Global Flags", cmd.InheritedFlags())

	if cmd.HasAvailableSubCommands() {
		help.out.WriteString("\nRun `" + cmd.CommandPath() + " [command] --help` for the help of a command.\n")
	}

	_, err := io.WriteString(dst, help.out.String())
	if err != nil {
		return fmt.Errorf("print help of %s: %w", cmd.CommandPath(), err)
	}

	return nil
}

func (h *helpWriter) section(title, body string) {
	h.out.WriteString("\n" + h.paint(sgrHeading, title+":") + "\n" + strings.TrimRight(body, "\n") + "\n")
}

func (h *helpWriter) usage(cmd *cobra.Command) {
	var lines []string

	if cmd.Runnable() {
		lines = append(lines, exampleIndent+cmd.UseLine())
	}

	if cmd.HasAvailableSubCommands() {
		lines = append(lines, exampleIndent+cmd.CommandPath()+" [command]")
	}

	h.section("Usage", strings.Join(lines, "\n"))
}

func (h *helpWriter) commands(cmd *cobra.Command) {
	available := slices.DeleteFunc(slices.Clone(cmd.Commands()), func(sub *cobra.Command) bool {
		return !sub.IsAvailableCommand()
	})
	inGroup := func(id string) []*cobra.Command {
		return slices.DeleteFunc(slices.Clone(available), func(sub *cobra.Command) bool { return sub.GroupID != id })
	}

	for _, group := range cmd.Groups() {
		h.commandList(group.Title, inGroup(group.ID), cmd.NamePadding())
	}

	title := "Commands"
	if len(cmd.Groups()) > 0 {
		title = "Other commands"
	}

	h.commandList(title, inGroup(""), cmd.NamePadding())
}

func (h *helpWriter) commandList(title string, commands []*cobra.Command, padding int) {
	if len(commands) == 0 {
		return
	}

	rows := make([]definition, len(commands))
	for i, cmd := range commands {
		rows[i] = definition{term: exampleIndent + cmd.Name(), text: cmd.Short}
	}

	h.section(title, h.definitions(rows, len(exampleIndent)+padding))
}

func (h *helpWriter) flags(title string, flags *pflag.FlagSet) {
	if flags.HasAvailableFlags() {
		h.section(title, h.definitions(flagDefinitions(flags), 0))
	}
}

type definition struct {
	term string
	text string
}

// definitions lists rows with their texts in one column, at least minWidth
// wide terms before it.
func (h *helpWriter) definitions(rows []definition, minWidth int) string {
	width := minWidth
	for _, row := range rows {
		width = max(width, textWidth(row.term))
	}

	indent := strings.Repeat(" ", width+len(tableGap))
	lines := make([]string, len(rows))

	for i, row := range rows {
		gap := indent[textWidth(row.term):]
		lines[i] = h.paint(sgrName, row.term) + gap + wrap(row.text, h.width-len(indent), indent)
	}

	return strings.Join(lines, "\n")
}

func flagDefinitions(flags *pflag.FlagSet) []definition {
	var rows []definition

	flags.VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			rows = append(rows, flagDefinition(flag))
		}
	})

	return rows
}

func flagDefinition(flag *pflag.Flag) definition {
	term := flagIndent + "--" + flag.Name
	if flag.Shorthand != "" {
		term = exampleIndent + "-" + flag.Shorthand + ", --" + flag.Name
	}

	value, usage := pflag.UnquoteUsage(flag)
	isBool := flag.Value.Type() == "bool"

	if value != "" && !isBool {
		term += " " + value
	}

	if flag.NoOptDefVal != "" && !isBool {
		term += fmt.Sprintf("[=%q]", flag.NoOptDefVal)
	}

	switch flag.DefValue {
	case "", "0", "0s", "[]", "false":
	default:
		usage += " (default " + flag.DefValue + ")"
	}

	return definition{term: term, text: usage}
}
