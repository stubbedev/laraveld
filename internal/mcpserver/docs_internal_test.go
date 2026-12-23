package mcpserver

import (
	"os"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

func TestDocsNameEveryTool(t *testing.T) {
	t.Parallel()

	server, err := newToolServer(workspacetest.Process(t, t.TempDir(), nil))
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"../../docs/mcp.md", "../../README.md"} {
		text, err := os.ReadFile(path) //nolint:gosec // G304: a file of this repo
		if err != nil {
			t.Fatal(err)
		}

		for _, tool := range server.tools {
			if name := tool.Definition.Name; !strings.Contains(string(text), "`"+name+"`") {
				t.Errorf("%s does not name the tool %s", path, name)
			}
		}
	}
}
