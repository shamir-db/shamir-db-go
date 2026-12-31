package guide

import (
	"fmt"
	"os"
	"strings"
)

// Block is a block of code in a page.
type Block struct {
	// Language stands behind the fence, Line is the line of the fence.
	Language string
	Line     int
	Text     string
}

// fence begins and ends a block.
const fence = "```"

// Blocks reads the blocks of a page. A block that a test could overlook is an error: one
// without a language, and one that is no fence at the margin.
func Blocks(path string) ([]Block, error) {
	page, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var blocks []Block
	var open *Block
	var text []string
	for i, line := range strings.Split(string(page), "\n") {
		language, isFence := strings.CutPrefix(line, fence)
		switch {
		case isFence && open != nil:
			open.Text = strings.Join(text, "\n") + "\n"
			blocks = append(blocks, *open)
			open, text = nil, nil
		case isFence && language == "":
			return nil, fmt.Errorf("%s:%d: the block does not say its language", path, i+1)
		case isFence:
			open = &Block{Language: language, Line: i + 1}
		case open != nil:
			text = append(text, line)
		case strings.Contains(line, fence), strings.HasPrefix(line, "    "), strings.HasPrefix(line, "\t"), strings.HasPrefix(line, "~~~"):
			return nil, fmt.Errorf("%s:%d: a block of code stands between two lines with ``` at the margin", path, i+1)
		}
	}
	if open != nil {
		return nil, fmt.Errorf("%s:%d: the block has no end", path, open.Line)
	}
	return blocks, nil
}

// Rows are those of the first table under a heading of a page, without its head. The text of a
// cell is as it stands there.
func Rows(path, heading string) ([][]string, error) {
	page, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	_, below, found := strings.Cut("\n"+string(page), "\n## "+heading+"\n")
	if !found {
		return nil, fmt.Errorf("%s has no heading %q", path, heading)
	}
	var rows [][]string
	for line := range strings.Lines(below) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "|"):
			cells := strings.Split(strings.Trim(line, "|"), "|")
			for i := range cells {
				cells[i] = strings.TrimSpace(cells[i])
			}
			rows = append(rows, cells)
		case len(rows) > 0, strings.HasPrefix(line, "## "):
			return body(path, heading, rows)
		}
	}
	return body(path, heading, rows)
}

// body takes the head and the line below it away.
func body(path, heading string, rows [][]string) ([][]string, error) {
	if len(rows) < 3 {
		return nil, fmt.Errorf("%s has no table under %q", path, heading)
	}
	return rows[2:], nil
}
