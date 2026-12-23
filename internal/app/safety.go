package app

import (
	"strconv"

	"github.com/stubbedev/laraveld/internal/truncate"
)

// maxToolText bounds any single tool result so one fat payload (a Telescope
// request dump, a huge tinker echo, a giant package list) can't blow the
// model's context window.
const maxToolText = 200_000

// capResult truncates oversized text blocks in a tool result.
func capResult(result toolResult) toolResult {
	for i := range result.Content {
		if len(result.Content[i].Text) > maxToolText {
			result.Content[i].Text = truncate.UTF8(result.Content[i].Text, maxToolText) +
				"\n…[truncated: output exceeded " + strconv.Itoa(maxToolText) + " bytes]"
		}
	}

	return result
}
