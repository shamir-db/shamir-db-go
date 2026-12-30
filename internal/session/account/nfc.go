package account

import (
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

//go:embed nfc.txt
var nfcData string

// nfcTables are the parsed contents of nfc.txt.
type nfcTables struct {
	decompose map[rune][]rune
	compose   map[[2]rune]rune
	class     map[rune]uint8
}

var loadNFC = sync.OnceValues(func() (*nfcTables, error) { return parseNFC(nfcData) })

func parseNFC(data string) (*nfcTables, error) {
	t := &nfcTables{decompose: map[rune][]rune{}, compose: map[[2]rune]rune{}, class: map[rune]uint8{}}
	for line := range strings.Lines(data) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		var err error
		if head, class, ok := strings.Cut(line, ":"); ok {
			err = t.addClass(head, class)
		} else if whole, parts, ok := strings.Cut(line, "="); ok {
			err = t.addPair(whole, parts, true)
		} else if whole, parts, ok := strings.Cut(line, ">"); ok {
			err = t.addPair(whole, parts, false)
		} else {
			err = fmt.Errorf("unknown line %q", line)
		}
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (t *nfcTables) addClass(span, class string) error {
	from, to, _ := strings.Cut(span, "-")
	first, err1 := parseRune(from)
	last, err2 := parseRune(to)
	n, err3 := strconv.ParseUint(class, 10, 8)
	if err1 != nil || err2 != nil || err3 != nil || last < first {
		return fmt.Errorf("bad class line %q", span)
	}
	for r := first; r <= last; r++ {
		t.class[r] = uint8(n)
	}
	return nil
}

func (t *nfcTables) addPair(whole, parts string, composes bool) error {
	r, err := parseRune(whole)
	if err != nil {
		return err
	}
	var out []rune
	for part := range strings.SplitSeq(parts, "+") {
		p, err := parseRune(part)
		if err != nil {
			return err
		}
		out = append(out, p)
	}
	t.decompose[r] = out
	if composes {
		if len(out) != 2 {
			return fmt.Errorf("%q does not compose", whole)
		}
		t.compose[[2]rune{out[0], out[1]}] = r
	}
	return nil
}

func parseRune(hex string) (rune, error) {
	n, err := strconv.ParseUint(hex, 16, 21)
	return rune(n), err
}

// nfc returns the canonical composition of s (Unicode normalisation form C).
func (t *nfcTables) nfc(s string) string {
	var runes []rune
	for _, r := range s {
		runes = t.expand(runes, r)
	}
	t.order(runes)
	return string(t.join(runes))
}

// Hangul syllables are composed by arithmetic (Unicode 3.12).
const (
	hangulBase = 0xac00
	hangulL    = 0x1100
	hangulV    = 0x1161
	hangulT    = 0x11a7
	countL     = 19
	countV     = 21
	countT     = 28
	countAll   = countL * countV * countT
)

func (t *nfcTables) expand(out []rune, r rune) []rune {
	if s := r - hangulBase; s >= 0 && s < countAll {
		out = append(out, hangulL+s/(countV*countT), hangulV+s%(countV*countT)/countT)
		if tail := s % countT; tail != 0 {
			out = append(out, hangulT+tail)
		}
		return out
	}
	parts, ok := t.decompose[r]
	if !ok {
		return append(out, r)
	}
	for _, part := range parts {
		out = t.expand(out, part)
	}
	return out
}

// order sorts each run of combining characters by class, keeping equal ones.
func (t *nfcTables) order(runes []rune) {
	for i := 0; i < len(runes); {
		if t.class[runes[i]] == 0 {
			i++
			continue
		}
		end := i
		for end < len(runes) && t.class[runes[end]] != 0 {
			end++
		}
		slices.SortStableFunc(runes[i:end], func(a, b rune) int { return int(t.class[a]) - int(t.class[b]) })
		i = end
	}
}

// join composes in place.
func (t *nfcTables) join(runes []rune) []rune {
	out := runes[:0]
	starter := -1
	var last uint8
	for _, r := range runes {
		class := t.class[r]
		// r reaches the starter unless something between has its class or a higher one.
		if starter >= 0 && (starter == len(out)-1 || last < class) {
			if whole, ok := t.pair(out[starter], r); ok {
				out[starter] = whole
				continue
			}
		}
		if class == 0 {
			starter = len(out)
		}
		last = class
		out = append(out, r)
	}
	return out
}

func (t *nfcTables) pair(a, b rune) (rune, bool) {
	if l, v := a-hangulL, b-hangulV; l >= 0 && l < countL && v >= 0 && v < countV {
		return hangulBase + (l*countV+v)*countT, true
	}
	if s, tail := a-hangulBase, b-hangulT; s >= 0 && s < countAll && s%countT == 0 && tail > 0 && tail < countT {
		return a + tail, true
	}
	whole, ok := t.compose[[2]rune{a, b}]
	return whole, ok
}
