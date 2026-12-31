// Package module_test looks at what needs no connection.
package module_test

import (
	"math/rand/v2"
	"testing"

	"github.com/shamir-db/shamir-db-go/quic/internal/parts"
)

// The parts of a stream come in any order, and twice, and not always cut at the same places.
func TestPartsInAnyOrder(t *testing.T) {
	const size = 1000
	random := rand.New(rand.NewPCG(1, 2))
	for round := range 200 {
		var got parts.Parts
		var has [size + 1]bool
		for got.Front() < size {
			begin := random.Int64N(size)
			end := min(size, begin+random.Int64N(60))
			got.Add(begin, end)
			for i := begin; i < end; i++ {
				has[i] = true
			}
			front, gaps := int64(0), 0
			for has[front] {
				front++
			}
			// Every piece behind the front begins where nothing is before.
			for i := front + 1; i < size; i++ {
				if has[i] && !has[i-1] {
					gaps++
				}
			}
			if got.Front() != front || got.Gaps() != gaps {
				t.Fatalf("round %d: the front is %d with %d gaps, want %d with %d", round, got.Front(), got.Gaps(), front, gaps)
			}
		}
	}
}

// Whoever answers in the place of a server chooses the parts. They must not fill the memory.
func TestPartsThatFillNoMemory(t *testing.T) {
	const size = 100_000
	var backwards, empty parts.Parts
	for i := int64(size); i > 1; i-- {
		backwards.Add(i-1, i)
		empty.Add(i, i)
	}
	if backwards.Gaps() != 1 || backwards.Front() != 0 || empty.Gaps() != 0 {
		t.Errorf("%d and %d parts are kept", backwards.Gaps(), empty.Gaps())
	}
	backwards.Add(0, 1)
	if backwards.Front() != size || backwards.Gaps() != 0 {
		t.Errorf("at the end: %d, %d", backwards.Front(), backwards.Gaps())
	}
}
