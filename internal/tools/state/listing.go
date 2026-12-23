package state

import (
	"maps"

	"github.com/stubbedev/laraveld/internal/mcptool"
)

// listing is an answer that shows a list, one page at a time, beside what does
// not change from page to page.
type listing struct {
	answer map[string]any
	// key is where answer shows the rows; an empty key is an answer without a
	// list.
	key  string
	rows []any
	// more tells that rows follow these, and after is the position that
	// follows the row with an index.
	more  bool
	after func(row uint64) any
}

// unlisted is answer without a list.
func unlisted(answer map[string]any) listing {
	return listing{answer: answer, key: "", rows: nil, more: false, after: nil}
}

// listed is answer showing under key what show makes of each of found, of
// which the ones past limit only tell that more follow; after is the position
// that follows one.
func listed[T any](
	answer map[string]any, key string, found []T, limit uint32, show, after func(T) any,
) listing {
	page := found[:min(len(found), int(limit))]
	rows := make([]any, len(page))

	for i, row := range page {
		rows[i] = show(row)
	}

	return listing{
		answer: answer, key: key, rows: rows, more: len(found) > int(limit),
		after: func(row uint64) any { return after(page[row]) },
	}
}

// showing is the answer with rows as its list.
func (l listing) showing(rows []any) map[string]any {
	if l.key == "" {
		return l.answer
	}

	shown := maps.Clone(l.answer)
	shown[l.key] = rows

	return shown
}

// result is l as the page paging asks for.
func (l listing) result(paging mcptool.Paging) mcptool.Result {
	if l.key == "" {
		return mcptool.Data(l.answer)
	}

	return mcptool.Paged(paging, mcptool.Page[any]{
		Rows: l.rows, More: l.more,
		After:  func(shown uint64) any { return l.after(shown - 1) },
		Answer: func(rows []any) mcptool.Result { return mcptool.Data(l.showing(rows)) },
	})
}
