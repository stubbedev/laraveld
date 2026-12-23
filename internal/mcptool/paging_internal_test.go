package mcptool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const argFilter = "filter"

type listArgs struct {
	Rendering
	Paging

	Filter string `json:"filter,omitzero"`
	Limit  int    `json:"limit,omitzero"`
}

// listTool lists rows, all on one page.
func listTool(t *testing.T, name string, rows []string) Tool {
	t.Helper()

	var set Set

	Add(&set, Spec{Name: name, Description: "", Effect: Reads, Reach: Local},
		listArgs{Rendering: InTOON(), Paging: FirstPage(), Filter: "", Limit: 0},
		func(_ context.Context, _ *mcp.CallToolRequest, args listArgs) (Result, error) {
			skip, err := Resume(args.Paging, uint64(0))

			return Paged(args.Paging, Page[string]{
				Rows: rows[skip:], More: false,
				After:  func(shown uint64) any { return skip + shown },
				Answer: func(rows []string) Result { return Data(rows) },
			}), err
		})

	tools, err := set.Tools()
	if err != nil {
		t.Fatal(err)
	}

	return tools[0]
}

func answerOf(t *testing.T, tool Tool, args map[string]any) (string, *mcp.CallToolResult) {
	t.Helper()

	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	req := new(mcp.CallToolRequest)
	req.Params = new(mcp.CallToolParamsRaw)
	req.Params.Arguments = raw

	result, err := tool.Call(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}

	content, isText := result.Content[len(result.Content)-1].(*mcp.TextContent)
	if !isText {
		t.Fatalf("answer ends in a %T", result.Content[len(result.Content)-1])
	}

	return content.Text, result
}

func cursorIn(t *testing.T, note string) string {
	t.Helper()

	next, isNext := strings.CutPrefix(note, "next_cursor: ")
	if !isNext {
		t.Fatalf("answer ends in %.80q, want a next_cursor", note)
	}

	next, _, _ = strings.Cut(next, "\n")

	return next
}

func TestPagedSplitsBetweenRowsWhenTheAnswerIsTooLong(t *testing.T) {
	t.Parallel()

	const rowSize = maxText/2 - 1000

	rows := []string{"a", "b", "c", "d", "e"}
	for i := range rows {
		rows[i] = strings.Repeat(rows[i], rowSize)
	}

	tool := listTool(t, "list", rows)
	args := map[string]any{argFormat: string(JSON)}

	var got []string

	for range rows {
		note, result := answerOf(t, tool, args)

		content, isText := result.Content[0].(*mcp.TextContent)
		if !isText {
			t.Fatalf("a page is a %T", result.Content[0])
		}

		var page []string

		err := json.Unmarshal([]byte(content.Text), &page)
		if err != nil {
			t.Fatalf("a page is not whole JSON: %v", err)
		}

		got = append(got, page...)

		if len(result.Content) == 1 {
			break
		}

		args[argCursor] = cursorIn(t, note)
	}

	if strings.Join(got, "") != strings.Join(rows, "") {
		t.Errorf("pages hold %d rows, want each of the %d once", len(got), len(rows))
	}
}

// movedTo is the cursor next with another position.
func movedTo(t *testing.T, next string, position int) string {
	t.Helper()

	raw, err := base64.RawURLEncoding.DecodeString(next)
	if err != nil {
		t.Fatal(err)
	}

	var decoded cursor

	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		t.Fatal(err)
	}

	paging := Paging{Cursor: "", scope: decoded.Scope, start: nil}

	moved, err := paging.next(position)
	if err != nil {
		t.Fatal(err)
	}

	return moved
}

func TestCursorBelongsToItsArguments(t *testing.T) {
	t.Parallel()

	rows := []string{strings.Repeat("a", maxText-1000), strings.Repeat("b", maxText-1000)}
	tool := listTool(t, "list", rows)
	note, _ := answerOf(t, tool, map[string]any{argFilter: "x"})
	next := cursorIn(t, note)

	for name, test := range map[string]struct {
		tool Tool
		args map[string]any
		want string
	}{
		"other limit and format": {
			tool: tool, args: map[string]any{argFilter: "x", argLimit: 5, argFormat: string(JSON), argCursor: next}, want: "bbb",
		},
		"other filter": {
			tool: tool, args: map[string]any{argFilter: "y", argCursor: next}, want: errCursorElsewhere.Error(),
		},
		"other tool": {
			tool: listTool(t, "other", rows), args: map[string]any{argFilter: "x", argCursor: next},
			want: errCursorElsewhere.Error(),
		},
		"before the first row": {
			tool: tool, args: map[string]any{argFilter: "x", argCursor: movedTo(t, next, -1)},
			want: errCursorUnreadable.Error(),
		},
		"not a cursor": {tool: tool, args: map[string]any{argCursor: "?"}, want: errCursorUnreadable.Error()},
	} {
		if got, _ := answerOf(t, test.tool, test.args); !strings.Contains(got, test.want) {
			t.Errorf("%s: answer = %.80q, want %q", name, got, test.want)
		}
	}
}
