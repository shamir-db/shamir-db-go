// Package parts puts a stream together whose parts come in any order, and also twice.
package parts

import (
	"cmp"
	"slices"
)

// Parts is what is there of a stream. The zero value is nothing.
type Parts struct {
	front int64
	// ahead is what lies behind a gap, in order. No two of them touch.
	ahead []part
}

type part struct{ begin, end int64 }

// Front is how far the stream is there without a gap.
func (p *Parts) Front() int64 { return p.front }

// Gaps is how many gaps there are, which is also what Parts has to remember.
func (p *Parts) Gaps() int { return len(p.ahead) }

// Add says that the bytes from begin to end are there.
func (p *Parts) Add(begin, end int64) {
	begin = max(begin, p.front)
	if begin >= end {
		return
	}
	// Those from at to before are in one piece with this one.
	at, _ := slices.BinarySearchFunc(p.ahead, begin, func(a part, begin int64) int { return cmp.Compare(a.end, begin) })
	before := at
	for before < len(p.ahead) && p.ahead[before].begin <= end {
		begin, end = min(begin, p.ahead[before].begin), max(end, p.ahead[before].end)
		before++
	}
	if begin == p.front {
		p.front = end
		p.ahead = slices.Delete(p.ahead, 0, before)
		return
	}
	p.ahead = slices.Replace(p.ahead, at, before, part{begin, end})
}
