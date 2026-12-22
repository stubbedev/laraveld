package mcpjson_test

import (
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/mcpjson"
)

const (
	name  = "laraveld"
	entry = `{
  "mcpServers": {
    "laraveld": {
      "command": "vendor/bin/laraveld",
      "args": [
        "mcp"
      ]
    }
  }
}
`
)

func server() mcpjson.Server {
	return mcpjson.Server{Command: "vendor/bin/laraveld", Args: []string{"mcp"}}
}

func TestRegister(t *testing.T) {
	t.Parallel()

	for title, test := range map[string]struct{ content, want string }{
		"empty object": {`{}`, entry},
		"entry of the Composer plugin": {
			`{"mcpServers":{"laraveld":{"command":"vendor/stubbedev/laraveld/bin/laraveld-native","args":["mcp"]}}}`,
			entry,
		},
		"indentation of the file": {
			"{\n\t\"mcpServers\": {}\n}\n", strings.ReplaceAll(entry, "  ", "\t"),
		},
		"other settings keep their place and spelling": {
			`{"z":1.0,"mcpServers":{"laraveld":{"env":{"A":"\u00e9/<"},"args":[],"command":"x"},"other":{"url":"u"}},"a":[]}`,
			`{
  "z": 1.0,
  "mcpServers": {
    "laraveld": {
      "env": {
        "A": "\u00e9/<"
      },
      "args": [
        "mcp"
      ],
      "command": "vendor/bin/laraveld"
    },
    "other": {
      "url": "u"
    }
  },
  "a": []
}
`,
		},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()

			got, changed, err := mcpjson.Register([]byte(test.content), name, server())
			if err != nil || !changed || string(got) != test.want {
				t.Errorf("got %s, %t, %v, want %s", got, changed, err, test.want)
			}
		})
	}
}

func TestRegisterWithoutAFile(t *testing.T) {
	t.Parallel()

	got, changed, err := mcpjson.Register(nil, name, server())
	if err != nil || !changed || string(got) != entry {
		t.Errorf("got %s, %t, %v", got, changed, err)
	}
}

func TestRegisterLeavesACorrectEntryAlone(t *testing.T) {
	t.Parallel()

	const content = `{ "mcpServers": {"laraveld": {"command": "vendor/bin/laraveld", "args": ["mcp"], "env": {}}} }`

	got, changed, err := mcpjson.Register([]byte(content), name, server())
	if err != nil || changed || string(got) != content {
		t.Errorf("got %s, %t, %v", got, changed, err)
	}
}

func TestRegisterRefusesWhatItWouldBreak(t *testing.T) {
	t.Parallel()

	for content, want := range map[string]string{
		``:                                "EOF",
		`[]`:                              "not a JSON object",
		`{"a":1,}`:                        "invalid character",
		"{} // comment":                   "invalid character",
		`{"mcpServers":null}`:             "mcpServers",
		`{"mcpServers":{"laraveld":"x"}}`: "mcpServers.laraveld",
		`{"mcpServers":{"laraveld":{"url":"http"}}}`: "HTTP server",
	} {
		_, _, err := mcpjson.Register([]byte(content), name, server())
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", content, err, want)
		}
	}
}
