package ids

import (
	"bytes"
	"math"
	"testing"
)

func TestRecordText(t *testing.T) {
	counting := [16]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	for text, id := range map[string][16]byte{
		"1111111111111111":       {},
		"1111111111111112":       {15: 1},
		"12drXXUifSrRnXLGbXg8E":  counting,
		"YcVfxkQb6JRzqk5kF2tNLv": [16]byte(bytes.Repeat([]byte{0xff}, 16)),
	} {
		if got := FormatRecord(id); got != text {
			t.Errorf("FormatRecord(%x) = %q, want %q", id, got, text)
		}
		if got, ok := ParseRecord(text); !ok || got != id {
			t.Errorf("ParseRecord(%q) = %x, %v, want %x", text, got, ok, id)
		}
	}
}

func TestOtherRecordTexts(t *testing.T) {
	for _, text := range []string{
		"", "1", "111111111111111", "11111111111111111", "11111111111111112",
		"YcVfxkQb6JRzqk5kF2tNLw", "zzzzzzzzzzzzzzzzzzzzzz", "YcVfxkQb6JRzqk5kF2tNLv1",
		"0111111111111111", "111111111111111l", "2drXXUifSrRnXLGbXg8E", "12drXXUifSrRnXLGbXg8\u00c9",
	} {
		if id, ok := ParseRecord(text); ok || id != [16]byte{} {
			t.Errorf("ParseRecord(%q) = %x, %v", text, id, ok)
		}
	}
}

func TestFieldKeys(t *testing.T) {
	for id, key := range map[uint64][]byte{
		1:                  {1},
		255:                {255},
		256:                {0, 1},
		65535:              {255, 255},
		65536:              {0, 0, 1, 0},
		math.MaxUint32:     {255, 255, 255, 255},
		math.MaxUint32 + 1: {0, 0, 0, 0, 1, 0, 0, 0},
		math.MaxUint64:     {255, 255, 255, 255, 255, 255, 255, 255},
	} {
		if got := FieldKey(id); !bytes.Equal(got, key) {
			t.Errorf("FieldKey(%d) = %x, want %x", id, got, key)
		}
		if got, ok := ParseFieldKey(key); !ok || got != id {
			t.Errorf("ParseFieldKey(%x) = %d, %v", key, got, ok)
		}
	}
	for _, key := range [][]byte{nil, {}, {0}, {0, 0}, {1, 0}, {1, 2, 3}, {1, 2, 0, 0}, {1, 2, 3, 4, 5}, {1, 2, 3, 4, 0, 0, 0, 0}, {1, 2, 3, 4, 5, 6, 7, 8, 9}} {
		if id, ok := ParseFieldKey(key); ok {
			t.Errorf("ParseFieldKey(%x) = %d", key, id)
		}
	}
}
