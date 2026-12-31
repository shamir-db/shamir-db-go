package guide

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.md")
	read := func(lines ...string) ([]Block, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		return Blocks(path)
	}
	got, err := read("# A page", "```go", "a()", "", "\tb()", "```", "It prints", "```text", "```")
	want := []Block{{Language: "go", Line: 2, Text: "a()\n\n\tb()\n"}, {Language: "text", Line: 8, Text: "\n"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	for what, lines := range map[string][]string{
		"no language":             {"```", "a()", "```"},
		"no end":                  {"```go", "a()"},
		"a block in a list":       {"- so:", "  ```go", "  a()", "  ```"},
		"a block by its indent":   {"so:", "", "    a()"},
		"a block by tildes":       {"~~~go", "a()", "~~~"},
		"a block by a tabulator":  {"\ta()"},
		"a fence behind the text": {"so: ```a()```"},
	} {
		if got, err := read(lines...); err == nil {
			t.Errorf("%s: nothing is refused, and the blocks are %+v", what, got)
		}
	}
	if _, err := Blocks(path + ".not"); err == nil {
		t.Error("a page that is not there is no error")
	}
}

func TestRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.md")
	page := []string{"# A page", "| a | b |", "|---|---|", "| of | another |", "## Numbers", "Some.", "",
		"| what | how many |", "|---|---|", "| `one` | 1 |", "| two | 2, or 3 |", "", "| other | table |", "## Nothing", "a text", "## Later",
		"| x |", "|---|", "| y |"}
	if err := os.WriteFile(path, []byte(strings.Join(page, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	for heading, want := range map[string][][]string{
		"Numbers": {{"`one`", "1"}, {"two", "2, or 3"}},
		"Later":   {{"y"}},
		"Nothing": nil,
		"Number":  nil,
	} {
		got, err := Rows(path, heading)
		if !reflect.DeepEqual(got, want) || (err == nil) != (want != nil) {
			t.Errorf("%s: got %q, %v, want %q", heading, got, err, want)
		}
	}
}
