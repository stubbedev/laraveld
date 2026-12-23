// Package mcptooltest reads the answers of tools in tests.
package mcptooltest

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/mcptool"
)

// Text is the one text block of result in format.
func Text(t *testing.T, result mcptool.Result, format mcptool.Format) string {
	t.Helper()

	content := result.Render(format).Content
	if len(content) != 1 {
		t.Fatalf("result has %d blocks, want 1", len(content))
	}

	text, isText := content[0].(*mcp.TextContent)
	if !isText {
		t.Fatalf("result is a %T, want text", content[0])
	}

	return text.Text
}

// Failed reports whether result tells the client that the call failed.
func Failed(result mcptool.Result) bool { return result.Render(mcptool.TOON).IsError }
