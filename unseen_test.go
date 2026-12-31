package shamir

import (
	"testing"

	"github.com/shamir-db/shamir-db-go/receipt"
)

// Who follows a log for a year does not keep the number of every line.
func TestLinesThatAreRemembered(t *testing.T) {
	seen := map[uint64]struct{}{}
	const pages = 5 * ringLines / maxLogLines
	for page := range pages {
		lines := make([]receipt.LogLine, maxLogLines)
		for i := range lines {
			seq := uint64(page*maxLogLines + i + 1)
			lines[i].Seq = &seq
		}
		if got := unseen(lines, seen); len(got) != maxLogLines {
			t.Fatalf("page %d has %d new lines", page, len(got))
		}
		if len(seen) > 2*ringLines+maxLogLines {
			t.Fatalf("%d numbers are kept after page %d", len(seen), page)
		}
	}
	// All lines that the server can still have are known.
	for _, back := range []uint64{0, 1, maxLogLines, ringLines - 1} {
		seq := uint64(pages*maxLogLines) - back
		if got := unseen([]receipt.LogLine{{Seq: &seq}}, seen); len(got) != 0 {
			t.Errorf("the line %d before the last one is new again", back)
		}
	}
	// A line without a number is never taken for another one.
	for range 2 {
		if got := unseen(make([]receipt.LogLine, 2), seen); len(got) != 2 {
			t.Errorf("%d of 2 lines without a number are left", len(got))
		}
	}
}
