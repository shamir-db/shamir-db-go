package migration_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importsOf reads what the files of a package import, the tests left out, with those of every
// system.
func importsOf(t *testing.T, dir string) []string {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, file := range files {
		if name := file.Name(); !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, file.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range parsed.Imports {
			path, err := strconv.Unquote(one.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			paths = append(paths, path)
		}
	}
	return paths
}

// Whoever only builds requests gets neither the client nor a library of others with it.
func TestBuildersNeedNoClient(t *testing.T) {
	const module = "github.com/shamir-db/shamir-db-go"
	for _, builder := range []string{"value", "query", "ddl", "admin", "migration"} {
		seen, todo := map[string]bool{}, []string{builder}
		for len(todo) > 0 {
			at := todo[0]
			todo = todo[1:]
			if seen[at] {
				continue
			}
			seen[at] = true
			for _, path := range importsOf(t, filepath.Join("..", filepath.FromSlash(at))) {
				inside, isOurs := strings.CutPrefix(path, module+"/")
				switch host, _, _ := strings.Cut(path, "/"); {
				case path == module, strings.HasPrefix(inside, "internal/transport"), strings.HasPrefix(inside, "internal/session"):
					t.Errorf("package %s needs the client: %s imports %s", builder, at, path)
				case isOurs:
					todo = append(todo, inside)
				case strings.Contains(host, "."):
					t.Errorf("package %s needs another module: %s imports %s", builder, at, path)
				}
			}
		}
	}
}
