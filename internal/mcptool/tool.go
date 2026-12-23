// Package mcptool defines MCP tools by the Go types of their arguments: the
// input schema, the defaults and the decoding all follow from one struct.
package mcptool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/typeschema"
)

// CallTimeout caps the wall-clock time of one tool call; a PHP boot can be
// slow on a cold app.
const CallTimeout = 60 * time.Second

// Effect is what a tool does to the app it is called on.
type Effect int

// The effects a tool can have.
const (
	// Reads changes nothing.
	Reads Effect = iota
	// Changes alters state without losing any.
	Changes
	// Destroys may lose state.
	Destroys
)

// Reach is whether a tool talks to more than the app and its local services.
type Reach int

// The reaches a tool can have.
const (
	Local Reach = iota
	Internet
)

// Spec is what a client is told about a tool besides its arguments.
type Spec struct {
	Name        string
	Description string
	Effect      Effect
	Reach       Reach
}

func (s Spec) annotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           "",
		ReadOnlyHint:    s.Effect == Reads,
		DestructiveHint: new(s.Effect == Destroys),
		IdempotentHint:  false,
		OpenWorldHint:   new(s.Reach == Internet),
	}
}

// Enumerated is an argument type that takes one of a fixed set of values.
type Enumerated interface {
	Values() []string
}

// Handler answers one call of a tool whose arguments are an A.
type Handler[A any] func(ctx context.Context, req *mcp.CallToolRequest, args A) (Result, error)

// Tool is one MCP tool: its definition and what answers a call.
type Tool struct {
	Definition *mcp.Tool
	Call       mcp.ToolHandler
}

// Set collects tools and the first error in defining one.
type Set struct {
	tools []Tool
	err   error
}

// Tools are the tools added to s, or why one could not be defined.
func (s *Set) Tools() ([]Tool, error) { return s.tools, s.err }

// Add defines the tool spec names. A's fields are its arguments: the json tag
// names one, and makes it optional with omitzero; jsonschema describes it;
// minimum and maximum bound it. An argument left out keeps its value in
// defaults.
func Add[A any](set *Set, spec Spec, defaults A, handle Handler[A]) {
	tool, err := define(spec, defaults, handle)
	if err != nil {
		set.err = cmp.Or(set.err, fmt.Errorf("define tool %s: %w", spec.Name, err))

		return
	}

	set.tools = append(set.tools, tool)
}

func define[A any](spec Spec, defaults A, handle Handler[A]) (Tool, error) {
	schema, err := inputSchema(defaults)
	if err != nil {
		return Tool{}, err
	}

	resolved, err := schema.Resolve(nil)
	if err != nil {
		return Tool{}, fmt.Errorf("resolve the input schema: %w", err)
	}

	definition := new(mcp.Tool)
	definition.Name = spec.Name
	definition.Description = spec.Description
	definition.Annotations = spec.annotations()
	definition.InputSchema = schema

	call := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ctx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()

		args, err := decode(req.Params.Arguments, resolved, defaults)
		if err == nil {
			err = bindCursor(spec.Name, &args)
		}

		if err != nil {
			return Refusal("Invalid arguments: " + err.Error()).Render(TOON), nil
		}

		result, err := handle(ctx, req, args)
		if err != nil {
			result = Refusal("Error: " + err.Error())
		}

		return result.Render(formatOf(args)), nil
	}

	return Tool{Definition: definition, Call: call}, nil
}

func inputSchema[A any](defaults A) (*jsonschema.Schema, error) {
	types := map[reflect.Type]*jsonschema.Schema{}

	for _, field := range reflect.VisibleFields(reflect.TypeFor[A]()) {
		if enum, ok := reflect.TypeAssert[Enumerated](reflect.Zero(field.Type)); ok {
			types[field.Type] = typeschema.Enum(enum.Values())
		}
	}

	schema, err := typeschema.For[A](types)
	if err != nil {
		return nil, fmt.Errorf("derive the input schema: %w", err)
	}

	raw, err := json.Marshal(defaults)
	if err != nil {
		return nil, fmt.Errorf("encode the defaults: %w", err)
	}

	var values map[string]json.RawMessage

	err = json.Unmarshal(raw, &values)
	if err != nil {
		return nil, fmt.Errorf("decode the defaults: %w", err)
	}

	for name, value := range values {
		if !slices.Contains(schema.Required, name) {
			schema.Properties[name].Default = value
		}
	}

	return schema, nil
}

var errNotAnObject = errors.New("the arguments are not a JSON object")

// decode reads raw over defaults, once it is valid under schema.
func decode[A any](raw json.RawMessage, schema *jsonschema.Resolved, defaults A) (A, error) {
	given := map[string]any{}

	if len(raw) > 0 {
		err := json.Unmarshal(raw, &given)
		if err != nil {
			return defaults, fmt.Errorf("%w: %w", errNotAnObject, err)
		}
	}

	err := schema.Validate(given)
	if err != nil {
		return defaults, fmt.Errorf("%w", err)
	}

	args := defaults

	if len(raw) > 0 {
		err = json.Unmarshal(raw, &args)
		if err != nil {
			return defaults, fmt.Errorf("decode them: %w", err)
		}
	}

	return args, nil
}

// bindCursor reads the cursor among args, when the tool answers in pages.
func bindCursor[A any](tool string, args *A) error {
	paging, pages := any(args).(interface{ bind(scope string) error })
	if !pages {
		return nil
	}

	scope, err := scopeOf(tool, *args)
	if err != nil {
		return err
	}

	return paging.bind(scope)
}
