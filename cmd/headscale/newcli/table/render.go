package table

import (
	"io"
	"strings"
	"time"

	"github.com/clipperhouse/displaywidth"
)

// Render writes rows as a table of shown, for a pipe: no colour, no
// truncation, one line per row. [Columns.Pick] chooses the columns.
func Render[R any](w io.Writer, rows []R, shown Columns[R], now time.Time) error {
	lines := make([][]string, 0, len(rows)+1)

	header := make([]string, len(shown))
	for i, c := range shown {
		header[i] = c.header()
	}

	lines = append(lines, header)

	for _, r := range rows {
		line := make([]string, len(shown))
		for i, c := range shown {
			line[i] = c.cell(r, now, false)
		}

		lines = append(lines, line)
	}

	return aligned(w, lines)
}

// aligned writes lines of cells in columns: each as wide as its widest
// cell on the screen, two spaces apart. The last cell of a line is not
// padded, nor is a cell that only empty cells follow, so a line ends in
// what its cells hold.
func aligned(w io.Writer, lines [][]string) error {
	var widths []int

	for _, line := range lines {
		for i, cell := range line {
			if i == len(widths) {
				widths = append(widths, 0)
			}

			widths[i] = max(widths[i], width(cell))
		}
	}

	var b strings.Builder

	for _, line := range lines {
		last := len(line) - 1
		for last > 0 && line[last] == "" {
			last--
		}

		for i, cell := range line[:last+1] {
			b.WriteString(cell)

			if i < last {
				b.WriteString(strings.Repeat(" ", widths[i]-width(cell)+2))
			}
		}

		b.WriteByte('\n')
	}

	_, err := io.WriteString(w, b.String())

	return err
}

// width counts display cells using the same grapheme boundaries as fit.
// Limit: a cell or list entry is measured alone. A text that begins with a
// mark that joins the space before it (U+FE0F) or ends with a prepend
// character that joins the space after it (U+0600) makes what is written
// differ from what was measured by its own join, and the joins add up: a row
// or list with several such texts can run several cells past the screen,
// which then wraps it. Terminals disagree on these joins, so the renderer
// does not guess, and no text is changed to avoid them.
func width(s string) int { return (displaywidth.Options{}).String(s) }
