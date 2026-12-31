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
