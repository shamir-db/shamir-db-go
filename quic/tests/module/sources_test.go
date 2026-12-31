package module_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// What others build uses the public API of the main module alone, because Go gives them the
// newest main module that anybody asks for, and nothing promises what is internal there. And it
// has no tests beside it: `go mod tidy` of a program reads the tests of the packages that it
// imports, so those would need what the tests here do.
func TestWhatOthersBuild(t *testing.T) {
	const main, own = "github.com/shamir-db/shamir-db-go", "github.com/shamir-db/shamir-db-go/quic"
	root := filepath.Join("..", "..")
	seen := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == filepath.Join(root, "tests") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		seen++
		if strings.HasSuffix(path, "_test.go") {
			t.Errorf("%s belongs below tests", path)
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, one := range parsed.Imports {
			imported, err := strconv.Unquote(one.Path.Value)
			if err != nil {
				return err
			}
			isOwn := strings.HasPrefix(imported, own+"/internal/")
			if strings.HasPrefix(imported, main+"/") && !isOwn && (strings.Contains(imported, "/internal/") || strings.Contains(imported, "/tests/")) {
				t.Errorf("%s imports %s", path, imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Error("there were no files to look at")
	}
}
