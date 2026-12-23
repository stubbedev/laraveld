package mcptool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type greetArgs struct {
	Rendering

	Name  string   `json:"name"           jsonschema:"Whom to greet."`
	Times int      `json:"times,omitzero" jsonschema:"How often."     maximum:"3" minimum:"1"`
	Tags  []string `json:"tags,omitzero"  jsonschema:"Labels."`
}

func greetTool(t *testing.T) Tool {
	t.Helper()

	var set Set

	Add(&set, Spec{Name: "greet", Description: "", Effect: Reads, Reach: Local},
		greetArgs{Rendering: InTOON(), Name: "", Times: 2, Tags: nil},
		func(_ context.Context, _ *mcp.CallToolRequest, args greetArgs) (Result, error) {
			return Data(map[string]any{"name": args.Name, "times": args.Times}), nil
		})

	tools, err := set.Tools()
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools = %v, %v", tools, err)
	}

	return tools[0]
}

func TestToolChecksAndDefaultsItsArguments(t *testing.T) {
	t.Parallel()

	tool := greetTool(t)

	for args, want := range map[string]struct {
		text   string
		failed bool
	}{
		`{"name":"Ada"}`:                 {text: "name: Ada\ntimes: 2", failed: false},
		`{"name":"Ada","times":3}`:       {text: "name: Ada\ntimes: 3", failed: false},
		`{"name":"Ada","format":"json"}`: {text: `"times": 2`, failed: false},
		``:                               {text: `missing properties: ["name"]`, failed: true},
		`{"name":"Ada","times":4}`:       {text: "maximum", failed: true},
		`{"name":"Ada","tags":null}`:     {text: "tags", failed: true},
		`{"name":"Ada","format":"xml"}`:  {text: "enum", failed: true},
		`{"name":"Ada","tiems":3}`:       {text: "tiems", failed: true},
		`["Ada"]`:                        {text: errNotAnObject.Error(), failed: true},
	} {
		req := new(mcp.CallToolRequest)
		req.Params = new(mcp.CallToolParamsRaw)
		req.Params.Arguments = json.RawMessage(args)

		got, err := tool.Call(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}

		content, isText := got.Content[0].(*mcp.TextContent)
		if !isText || got.IsError != want.failed || !strings.Contains(content.Text, want.text) {
			t.Errorf(
				"greet(%s) = %+v, failed %v; want %q, failed %v",
				args,
				content,
				got.IsError,
				want.text,
				want.failed,
			)
		}
	}
}

func TestToolSchemaCarriesDefaultsBoundsAndEffect(t *testing.T) {
	t.Parallel()

	definition := greetTool(t).Definition

	raw, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`"required":["name"]`, `"default":2`, `"maximum":3`, `"enum":["toon","json"]`, `"readOnlyHint":true`,
		`"tags":{"type":"array","items":{"type":"string"}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("definition %s\nwant it to contain %s", raw, want)
		}
	}
}

func TestSetReportsAToolItCannotDefine(t *testing.T) {
	t.Parallel()

	type broken struct {
		Limit int `json:"limit" minimum:"few"`
	}

	var set Set

	Add(&set, Spec{Name: "broken", Description: "", Effect: Reads, Reach: Local}, broken{Limit: 0},
		func(context.Context, *mcp.CallToolRequest, broken) (Result, error) { return Text(""), nil })

	_, err := set.Tools()
	if err == nil || !strings.Contains(err.Error(), "define tool broken") {
		t.Errorf("Tools() = %v, want the tool that cannot be defined", err)
	}
}
