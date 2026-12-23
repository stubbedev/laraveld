package mcptool

import (
	"slices"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/truncate"
)

// Format is how a tool writes the data it answers with.
type Format string

// The formats a call may ask for.
const (
	TOON Format = "toon"
	JSON Format = "json"
)

// Values are the formats a call may ask for.
func (Format) Values() []string { return []string{string(TOON), string(JSON)} }

// Rendering is the arguments of a tool that answers with data.
type Rendering struct {
	Format Format `json:"format,omitzero" jsonschema:"Output format. toon is compact."`
}

// InTOON is the default Rendering.
func InTOON() Rendering { return Rendering{Format: TOON} }

func (r Rendering) format() Format { return r.Format }

func formatOf(args any) Format {
	if rendering, ok := args.(interface{ format() Format }); ok {
		return rendering.format()
	}

	return TOON
}

// block is one part of an answer: data to render in the call's format, or
// text when data is nil.
type block struct {
	data any
	text string
}

func (b block) render(format Format) string {
	if b.data == nil {
		return b.text
	}

	return encode(b.data, format)
}

// Result is what a tool answers with.
type Result struct {
	blocks []block
	failed bool
	// paged is the answer when it depends on how much fits the format.
	paged func(format Format) Result
}

// Data answers with value in the format the call asked for.
func Data(value any) Result {
	return Result{blocks: []block{{data: value, text: ""}}, failed: false, paged: nil}
}

// Text answers with text as it is.
func Text(text string) Result {
	return Result{blocks: []block{{data: nil, text: text}}, failed: false, paged: nil}
}

// Refusal answers that the call was not carried out, and why.
func Refusal(reason string) Result {
	return Result{blocks: []block{{data: nil, text: reason}}, failed: true, paged: nil}
}

// WithNote is r followed by note.
func (r Result) WithNote(note string) Result {
	r.blocks = append(slices.Clone(r.blocks), block{data: nil, text: note})

	return r
}

// maxText bounds one block of an answer, so that a huge payload cannot fill
// the model's context window.
const maxText = 200_000

// Render is r as the MCP protocol carries it, its data written in format.
func (r Result) Render(format Format) *mcp.CallToolResult {
	if r.paged != nil {
		return r.paged(format).Render(format)
	}

	out := new(mcp.CallToolResult)
	out.IsError = r.failed
	out.Content = make([]mcp.Content, len(r.blocks))

	for index, part := range r.blocks {
		text := part.render(format)
		if len(text) > maxText {
			text = truncate.UTF8(text, maxText) + "\n…[truncated: output exceeded " + strconv.Itoa(maxText) + " bytes]"
		}

		out.Content[index] = &mcp.TextContent{Text: text, Meta: nil, Annotations: nil}
	}

	return out
}

// overflows reports whether a block of r is longer than an answer may be.
func (r Result) overflows(format Format) bool {
	return slices.ContainsFunc(r.blocks, func(part block) bool { return len(part.render(format)) > maxText })
}
