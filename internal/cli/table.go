package cli

import (
	"io"
	"strings"
	"unicode/utf8"
)

const tableGap = "  "

type cell struct {
	text string
	sgr  string
}

func plainCell(text string) cell { return cell{text: text, sgr: ""} }

func textWidth(text string) int { return utf8.RuneCountInString(text) }

// writeTable writes rows with their columns aligned. Cells are measured
// without their colours, and the last one of a row is not padded.
func writeTable(dst io.Writer, paint painter, rows [][]cell) {
	var widths []int

	for _, row := range rows {
		for column, cell := range row {
			if column == len(widths) {
				widths = append(widths, 0)
			}

			widths[column] = max(widths[column], textWidth(cell.text))
		}
	}

	var out strings.Builder

	for _, row := range rows {
		for column, cell := range row {
			text := cell.text
			if cell.sgr != "" {
				text = paint(cell.sgr, text)
			}

			out.WriteString(text)

			if column < len(row)-1 {
				out.WriteString(strings.Repeat(" ", widths[column]-textWidth(cell.text)) + tableGap)
			}
		}

		out.WriteByte('\n')
	}

	_, _ = io.WriteString(dst, out.String())
}
