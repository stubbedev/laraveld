package mcptool

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
)

// The arguments that may change from one page to the next.
const (
	argCursor = "cursor"
	argLimit  = "limit"
	argFormat = "format"
)

// Paging is the argument of a tool that answers in pages.
type Paging struct {
	Cursor string `json:"cursor,omitzero" jsonschema:"next_cursor of an answer to the same arguments, for its next page."`

	// scope identifies the tool and arguments the cursor belongs to, and start
	// is the position it holds, nil on the first page.
	scope string
	start json.RawMessage
}

// FirstPage is the default Paging.
func FirstPage() Paging { return Paging{Cursor: "", scope: "", start: nil} }

// cursor is what the text of a cursor encodes.
type cursor struct {
	Scope    string          `json:"s"`
	Position json.RawMessage `json:"p"`
}

var (
	errCursorUnreadable = errors.New("the cursor is not a next_cursor of this tool")
	errCursorElsewhere  = errors.New(
		"the cursor belongs to other arguments; repeat the ones it came with, or leave it out to start over",
	)
)

// bind ties p to the call it is an argument of and reads its cursor.
func (p *Paging) bind(scope string) error {
	p.scope = scope

	if p.Cursor == "" {
		return nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(p.Cursor)
	if err != nil {
		return fmt.Errorf("%w: %w", errCursorUnreadable, err)
	}

	var decoded cursor

	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		return fmt.Errorf("%w: %w", errCursorUnreadable, err)
	}

	if decoded.Scope != scope {
		return errCursorElsewhere
	}

	p.start = decoded.Position

	return nil
}

// next is the cursor of the page that starts at position.
func (p *Paging) next(position any) (string, error) {
	at, err := json.Marshal(position)
	if err != nil {
		return "", fmt.Errorf("encode the position of the next page: %w", err)
	}

	raw, err := json.Marshal(cursor{Scope: p.scope, Position: at})
	if err != nil {
		return "", fmt.Errorf("encode the cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// scopeOf identifies a call of tool by the arguments that select what it
// answers with.
func scopeOf(tool string, args any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", fmt.Errorf("encode the arguments: %w", err)
	}

	var selecting map[string]any

	err = json.Unmarshal(raw, &selecting)
	if err != nil {
		return "", fmt.Errorf("decode the arguments: %w", err)
	}

	for _, name := range []string{argCursor, argLimit, argFormat} {
		delete(selecting, name)
	}

	raw, err = json.Marshal([]any{tool, selecting})
	if err != nil {
		return "", fmt.Errorf("encode the selecting arguments: %w", err)
	}

	const scopeBytes = 6

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:scopeBytes]), nil
}

// Resume is the position the call's page starts at: first without a cursor.
func Resume[P any](paging Paging, first P) (P, error) {
	if paging.start == nil {
		return first, nil
	}

	var position P

	err := json.Unmarshal(paging.start, &position)
	if err != nil {
		return first, fmt.Errorf("%w: %w", errCursorUnreadable, err)
	}

	return position, nil
}

// Page is one page of a longer list.
type Page[T any] struct {
	// Rows are the rows of the page, in the order further pages continue in.
	Rows []T
	// More tells that rows follow these.
	More bool
	// After is the position that follows the first shown of Rows.
	After func(shown uint64) any
	// Answer is the answer that shows rows.
	Answer func(rows []T) Result
}

// Paged answers with as many rows of page as fit an answer, and with the
// cursor of the next page when any are left.
func Paged[T any](paging Paging, page Page[T]) Result {
	return Result{blocks: nil, failed: false, paged: func(format Format) Result {
		shown := len(page.Rows)
		if page.Answer(page.Rows).overflows(format) {
			// The first size that does not fit, less one; a single row is cut instead.
			shown = max(1, sort.Search(len(page.Rows), func(size int) bool {
				return page.Answer(page.Rows[:size]).overflows(format)
			})-1)
		}

		answer := page.Answer(slices.Clone(page.Rows[:shown]))
		if !page.More && shown == len(page.Rows) {
			return answer
		}

		next, err := paging.next(page.After(uint64(len(page.Rows[:shown]))))
		if err != nil {
			return Refusal("Error: " + err.Error())
		}

		return answer.WithNote("next_cursor: " + next + "\n(more follows: repeat the call with this as `cursor`)")
	}}
}
