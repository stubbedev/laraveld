package mcpserver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

// toolClient calls the tools for one app as an MCP client does: by name, with
// JSON arguments.
type toolClient struct {
	server toolServer
	root   string
}

func newToolClient(t *testing.T, files laraveltest.Files) toolClient {
	t.Helper()

	return newToolClientIn(t, files, nil)
}

// newToolClientIn is a toolClient of a server whose environment is environ.
func newToolClientIn(t *testing.T, files laraveltest.Files, environ map[string]string) toolClient {
	t.Helper()

	root := laraveltest.App(t, files)

	server, err := newToolServer(workspacetest.Process(t, root, environ))
	if err != nil {
		t.Fatal(err)
	}

	return toolClient{server: server, root: root}
}

type toolAnswer struct {
	text    string
	isError bool
}

func (c toolClient) call(t *testing.T, name, args string) toolAnswer {
	t.Helper()

	req := new(mcp.CallToolRequest)
	req.Params = new(mcp.CallToolParamsRaw)
	req.Params.Name = name
	req.Params.Arguments = json.RawMessage(args)

	index := slices.IndexFunc(c.server.tools, func(tool mcptool.Tool) bool { return tool.Definition.Name == name })
	if index < 0 {
		t.Fatalf("no tool %s", name)
	}

	result, err := c.server.tools[index].Call(t.Context(), req)
	if err != nil {
		t.Fatalf("%s(%s): %v", name, args, err)
	}

	var text strings.Builder

	for _, block := range result.Content {
		content, isText := block.(*mcp.TextContent)
		if !isText {
			t.Fatalf("%s(%s) answered with a %T", name, args, block)
		}

		text.WriteString(content.Text)
	}

	return toolAnswer{text: text.String(), isError: result.IsError}
}

// toolCase is one call and what its answer must hold.
type toolCase struct {
	tool, args     string
	shown, hidden  []string
	expectsFailure bool
}

func ask(tool, args string) toolCase {
	return toolCase{tool: tool, args: args, shown: nil, hidden: nil, expectsFailure: false}
}

func (c toolCase) shows(texts ...string) toolCase {
	c.shown = texts

	return c
}

func (c toolCase) hides(texts ...string) toolCase {
	c.hidden = texts

	return c
}

func (c toolCase) fails() toolCase {
	c.expectsFailure = true

	return c
}

func (c toolClient) check(t *testing.T, cases map[string]toolCase) {
	t.Helper()

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := c.call(t, test.tool, test.args)
			if got.isError != test.expectsFailure {
				t.Fatalf(
					"%s(%s) isError = %v, want %v: %s",
					test.tool,
					test.args,
					got.isError,
					test.expectsFailure,
					got.text,
				)
			}

			for _, want := range test.shown {
				if !strings.Contains(got.text, want) {
					t.Errorf("%s(%s) = %s\nwant it to contain %q", test.tool, test.args, got.text, want)
				}
			}

			for _, unwanted := range test.hidden {
				if strings.Contains(got.text, unwanted) {
					t.Errorf("%s(%s) = %s\nwant it without %q", test.tool, test.args, got.text, unwanted)
				}
			}
		})
	}
}

// scriptedPHP is a laraveld.yaml whose PHP command prints output when its
// arguments contain command, and fails otherwise.
func scriptedPHP(t *testing.T, command, output string) string {
	t.Helper()

	outputFile := testfs.Script(t, "output", output)

	return "php: [" + testfs.Script(t, "php", "#!/bin/sh\ncase \"$*\" in\n*'"+command+"'*) cat '"+outputFile+
		"' ;;\n*) echo \"unexpected: $*\" >&2; exit 1 ;;\nesac\n") + "]\n"
}
