package account

import (
	"errors"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"alice", "alice"},
		{"Alice_01", "alice_01"},
		{"ＡＬＩＣＥ", "alice"},
		{"ΟΔΟΣ", "οδοσ"},
		{"STRASSE", "strasse"},
		{"straße", "straße"},
		{"İ", "i\u0307"},
		{"ｱﾘｽ", "アリス"},
		{"ｶﾞ", "ガ"},
		{"ﾊﾟ", "パ"},
		// Composed and decomposed forms are one name.
		{"JOSE\u0301", "jos\u00e9"},
		{"Jos\u00e9", "jos\u00e9"},
		// Marks in the wrong order: the dot below comes first.
		{"q\u0307\u0323", "q\u0323\u0307"},
		{"d\u0307\u0323", "\u1e0d\u0307"},
		// A singleton is replaced and never comes back.
		{"\u212b", "\u00e5"},
		// Hangul composes by arithmetic.
		{"\u1112\u1161\u11ab", "\ud55c"},
		{"\ud558\u11ab", "\ud55c"},
		{"\u1112\u1161", "\ud558"},
		// A pair that is excluded from composition stays apart.
		{"\u0958", "\u0915\u093c"},
		// A mark of the same class in between keeps the second one away.
		{"a\u0315\u0300\u05ae\u0062", "\u00e0\u05ae\u0315b"},
	}
	for _, c := range cases {
		if got, err := Normalize(c.raw); err != nil || got != c.want {
			t.Errorf("%+q: got %+q, %v, want %+q", c.raw, got, err, c.want)
		}
		if again, err := Normalize(c.want); err != nil || again != c.want {
			t.Errorf("%+q is not stable: %+q, %v", c.want, again, err)
		}
	}
}

func TestNormalizeRefuses(t *testing.T) {
	cases := map[string]string{
		"empty":          "",
		"white space":    " \u3000\t",
		"not UTF-8":      "a\xff",
		"256 bytes":      strings.Repeat("a", 256),
		"128 characters": strings.Repeat("é", 128),
	}
	for name, raw := range cases {
		_, err := Normalize(raw)
		var f *fault.Error
		if !errors.As(err, &f) || f.Kind != fault.Local || f.Code != fault.CodeAccount {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Normalize(strings.Repeat("a", 255)); err != nil {
		t.Errorf("255 bytes: %v", err)
	}
}

func TestNormalisationData(t *testing.T) {
	tables, err := loadNFC()
	if err != nil {
		t.Fatal(err)
	}
	if len(tables.decompose) != 2061 || len(tables.compose) != 941 || len(tables.class) != 922 {
		t.Errorf("%d decompositions, %d compositions, %d classes", len(tables.decompose), len(tables.compose), len(tables.class))
	}
	for _, line := range []string{"nonsense", "C0=zz+300", "C0=41", "zz=41+300", "300-2FF:1", "300-301:999", "300:1"} {
		if _, err := parseNFC(line); err == nil {
			t.Errorf("the line %q is accepted", line)
		}
	}
}

func TestCheckNewPassword(t *testing.T) {
	good := []string{"twelve chars", "пароль из слов", strings.Repeat("ab", 512)}
	for _, password := range good {
		if err := CheckNewPassword([]byte(password)); err != nil {
			t.Errorf("%d bytes: %v", len(password), err)
		}
	}
	bad := map[string]string{
		"empty":           "",
		"eleven":          "eleven char",
		"1025 characters": strings.Repeat("ab", 512) + "c",
		"white space":     strings.Repeat(" \u00a0\t", 4),
		"one character":   strings.Repeat("я", 12),
		"not UTF-8":       "twelve chars\xff",
	}
	for name, password := range bad {
		err := CheckNewPassword([]byte(password))
		var f *fault.Error
		if !errors.As(err, &f) || f.Code != fault.CodePassword {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if password != "" && strings.Contains(err.Error(), password) {
			t.Errorf("%s: the error shows the password", name)
		}
	}
}
