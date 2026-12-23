package app

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/clock/clocktest"
	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

// toolClient calls the tools for one app as an MCP client does: by name, with
// JSON arguments.
type toolClient struct {
	server toolServer
	root   string
}

func newToolClient(t *testing.T, files laraveltest.Files) toolClient {
	t.Helper()

	tools, err := loadTools()
	if err != nil {
		t.Fatal(err)
	}

	env := testToolEnv(t)
	env.getenv = func(string) string { return "" }
	env.processEnv = func(string) (string, bool) { return "", false }
	env.clock = clocktest.New(stateNow())

	return toolClient{server: toolServer{env: env, tools: tools}, root: laraveltest.App(t, files)}
}

type toolAnswer struct {
	text    string
	isError bool
}

func (c toolClient) call(t *testing.T, name string, args map[string]any) toolAnswer {
	t.Helper()

	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	req := new(mcp.CallToolRequest)
	req.Params = new(mcp.CallToolParamsRaw)
	req.Params.Name = name
	req.Params.Arguments = raw
	req.Extra = new(mcp.RequestExtra)
	req.Extra.Header = http.Header{rootHeaderNames()[0]: {c.root}}

	result, err := c.server.dispatchCall(context.WithoutCancel(t.Context()), req)
	if err != nil {
		t.Fatalf("%s(%s): %v", name, raw, err)
	}

	var text strings.Builder

	for _, block := range result.Content {
		content, isText := block.(*mcp.TextContent)
		if !isText {
			t.Fatalf("%s(%s) answered with a %T", name, raw, block)
		}

		text.WriteString(content.Text)
	}

	return toolAnswer{text: text.String(), isError: result.IsError}
}

// decode calls the tool for a JSON answer and decodes it into out.
func (c toolClient) decode(t *testing.T, name string, args map[string]any, out any) {
	t.Helper()

	withFormat := map[string]any{"format": formatJSON}
	for key, value := range args {
		withFormat[key] = value
	}

	answer := c.call(t, name, withFormat)
	if answer.isError {
		t.Fatalf("%s(%v) failed: %s", name, args, answer.text)
	}

	err := json.Unmarshal([]byte(answer.text), out)
	if err != nil {
		t.Fatalf("%s(%v): decode %s: %v", name, args, answer.text, err)
	}
}

type toolCase struct {
	tool    string
	args    map[string]any
	want    []string
	exclude []string
	isError bool
}

func (c toolClient) check(t *testing.T, cases map[string]toolCase) {
	t.Helper()

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := c.call(t, test.tool, test.args)
			if got.isError != test.isError {
				t.Fatalf("%s(%v) isError = %v, want %v: %s", test.tool, test.args, got.isError, test.isError, got.text)
			}

			for _, want := range test.want {
				if !strings.Contains(got.text, want) {
					t.Errorf("%s(%v) = %s\nwant it to contain %q", test.tool, test.args, got.text, want)
				}
			}

			for _, unwanted := range test.exclude {
				if strings.Contains(got.text, unwanted) {
					t.Errorf("%s(%v) = %s\nwant it without %q", test.tool, test.args, got.text, unwanted)
				}
			}
		})
	}
}

// scriptedPHP is a laraveld.yaml whose PHP command prints output when its
// arguments contain command, and fails otherwise.
func scriptedPHP(t *testing.T, command, output string) string {
	t.Helper()

	outputFile := writeScript(t, "output", output)

	return "php: [" + writeScript(t, "php", "#!/bin/sh\ncase \"$*\" in\n*'"+command+"'*) cat '"+outputFile+
		"' ;;\n*) echo \"unexpected: $*\" >&2; exit 1 ;;\nesac\n") + "]\n"
}

func TestConfigShowsSecretsOfTheLocalApp(t *testing.T) {
	t.Parallel()

	client := newToolClient(t, laraveltest.Files{
		"config/app.php": `<?php return ['key' => 'base64:local', 'name' => 'Acme'];`,
		"config/database.php": `<?php return ['default' => 'mysql', 'connections' => [
    'mysql' => ['driver' => 'mysql', 'password' => 'hunter2'],
]];`,
	})

	client.check(t, map[string]toolCase{
		"one key":     {tool: "config", args: map[string]any{"key": "app.key"}, want: []string{"base64:local"}},
		"whole file":  {tool: "config", args: map[string]any{"key": "app"}, want: []string{"base64:local", "Acme"}},
		"connections": {tool: "db_connections", want: []string{"hunter2"}},
	})
}
