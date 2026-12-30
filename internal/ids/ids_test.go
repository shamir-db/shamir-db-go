package ids

import (
	"bytes"
	"math"
	"testing"
	"time"
)

// The first eight bytes are those of RecordId::from_ts in record_id.rs of the server.
func TestNewRecord(t *testing.T) {
	epoch := time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		now  time.Time
		want [8]byte
	}{
		{epoch.Add(2 * time.Hour), [8]byte{0, 0, 0, 1, 0xad, 0x27, 0x48, 0}},
		{epoch, [8]byte{3: 1}},
		{time.Unix(0, 0), [8]byte{3: 1}},
	} {
		first, second := NewRecord(row.now), NewRecord(row.now)
		if [8]byte(first[:8]) != row.want || [8]byte(second[:8]) != row.want {
			t.Errorf("%s: got %x and %x, want %x in front", row.now, first, second, row.want)
		}
		if first == second {
			t.Errorf("%s: two ids are equal: %x", row.now, first)
		}
	}
}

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
