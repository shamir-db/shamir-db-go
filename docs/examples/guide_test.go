// Package examples_test keeps the guide and the sources of its examples together.
package examples_test

import (
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
)

const root = "../.."

// firstSteps is checked from its top to its bottom by a test of its own, but for its programs.
const firstSteps = "first-steps.md"

// source is a file with examples.
type source struct {
	path     string
	lines    []string
	declared map[string]declaration
	examples []example
}

// example is a function that is run, and whose output is compared.
type example struct {
	name string
	// of are the lines of the function, and of what it uses in its file.
	of        []declaration
	output    []string
	unordered bool
}

// declaration is one at the top of a file, from its comment to its end.
type declaration struct {
	first, last int
	// uses are all names in it.
	uses map[string]bool
}

func linesOf(text string) []string { return strings.Split(strings.TrimRight(text, "\n"), "\n") }

// declarations are those of a file by the names that they declare.
func declarations(files *token.FileSet, file *ast.File) map[string]declaration {
	all := map[string]declaration{}
	for _, declared := range file.Decls {
		var names []string
		var comment *ast.CommentGroup
		switch declared := declared.(type) {
		case *ast.FuncDecl:
			names, comment = []string{declared.Name.Name}, declared.Doc
		case *ast.GenDecl:
			comment = declared.Doc
			for _, spec := range declared.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					names = append(names, spec.Name.Name)
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						names = append(names, name.Name)
					}
				}
			}
		}
		d := declaration{
			first: files.Position(declared.Pos()).Line, last: files.Position(declared.End()).Line, uses: map[string]bool{},
		}
		if comment != nil {
			d.first = files.Position(comment.Pos()).Line
		}
		ast.Inspect(declared, func(node ast.Node) bool {
			if name, isName := node.(*ast.Ident); isName {
				d.uses[name.Name] = true
			}
			return true
		})
		for _, name := range names {
			all[name] = d
		}
	}
	return all
}

// with gives a declaration and all that it uses, directly or not.
func with(name string, all map[string]declaration) (found []declaration) {
	seen := map[string]bool{name: true}
	for wait := []string{name}; len(wait) > 0; {
		one := all[wait[0]]
		wait = wait[1:]
		found = append(found, one)
		for other := range one.uses {
			if _, isHere := all[other]; isHere && !seen[other] {
				seen[other] = true
				wait = append(wait, other)
			}
		}
	}
	return found
}

func filesUnder(t *testing.T, directory, suffix string) (paths []string) {
	t.Helper()
	if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, suffix) {
			paths = append(paths, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

// ofQUIC has what a page shows of the module quic, which nothing in this module may import. Its
// live tests run it.
const ofQUIC = "../../quic/tests/live"

func sources(t *testing.T) (all []source) {
	t.Helper()
	for _, path := range append(filesUnder(t, ".", ".go"), filesUnder(t, ofQUIC, ".go")...) {
		if filepath.Base(path) == "guide_test.go" || filepath.Dir(path) == filepath.Join("internal", "guide") {
			continue
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := source{path: path, lines: linesOf(string(text))}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, text, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		runs := map[string]*doc.Example{}
		for _, one := range doc.Examples(file) {
			runs["Example"+one.Name] = one
		}
		s.declared = declarations(files, file)
		for name := range s.declared {
			run := runs[name]
			switch {
			case !strings.HasPrefix(name, "Example"):
			case !strings.HasSuffix(path, "_test.go"):
				t.Errorf("%s: %s is in no file of tests, so nothing runs it", path, name)
			case run == nil || run.Output == "":
				t.Errorf("%s: %s has no output to compare, so nothing runs it", path, name)
			default:
				s.examples = append(s.examples, example{
					name: name, of: with(name, s.declared), output: linesOf(run.Output), unordered: run.Unordered,
				})
			}
		}
		all = append(all, s)
	}
	return all
}

// find looks for a part of a block in some lines of the source, which may be indented further. It
// gives the line at which the part begins, counted from 1 like the others, or 0.
func (s source) find(part []string, from, to int) int {
	for i := from - 1; i+len(part) <= to; i++ {
		indent, isFirst := strings.CutSuffix(s.lines[i], part[0])
		if !isFirst || strings.Trim(indent, "\t") != "" {
			continue
		}
		isSame := true
		for j, line := range part {
			if line != "" {
				line = indent + line
			}
			isSame = isSame && s.lines[i+j] == line
		}
		if isSame {
			return i + 1
		}
	}
	return 0
}

// left stands in a block for lines of the source that it leaves out.
const left = "// ..."

// parts are the pieces of a block between the lines that it leaves out.
func parts(text string) (all [][]string) {
	var part []string
	for _, line := range append(linesOf(text), left) {
		if strings.TrimSpace(line) != left {
			part = append(part, line)
			continue
		}
		if len(part) > 0 {
			all = append(all, part)
		}
		part = nil
	}
	return all
}

// commandsOf are the commands of the first steps, which a test of its own knows.
func commandsOf(t *testing.T, page string) map[string]bool {
	t.Helper()
	blocks, err := guide.Blocks(page)
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]bool{}
	for _, block := range blocks {
		if block.Language == "sh" {
			for _, line := range linesOf(block.Text) {
				commands[line] = true
			}
		}
	}
	return commands
}

// Every block of code in the guide stands word by word in a source that the compiler reads, in
// an example that the live job runs or beside one. Every output is one that such a run was
// compared with. And every example stands in the guide.
func TestPages(t *testing.T) {
	all := sources(t)
	commands := commandsOf(t, filepath.Join("..", firstSteps))
	shown := map[string]bool{}
	for _, page := range pages(t) {
		blocks, err := guide.Blocks(page)
		if err != nil {
			t.Error(err)
			continue
		}
		// last are the examples that have the block before an output.
		var last []*example
		for _, block := range blocks {
			switch {
			case block.Language == "go":
				found := false
				for i := 0; i < len(all) && !found; i++ {
					if last, found = all[i].has(block.Text); found {
						for _, e := range last {
							shown[all[i].path+e.name] = true
						}
					}
				}
				if !found {
					t.Errorf("%s:%d: no source of docs/examples or quic/tests/live has this block:\n%s", page, block.Line, block.Text)
				}
			case filepath.Base(page) == firstSteps:
			case block.Language == "sh":
				for _, line := range linesOf(block.Text) {
					if !commands[line] {
						t.Errorf("%s:%d: nobody checks the command %q", page, block.Line, line)
					}
				}
			case block.Language != "text" && block.Language != "json":
				t.Errorf("%s:%d: nobody checks a block of the language %q", page, block.Line, block.Language)
			case !slices.ContainsFunc(last, func(e *example) bool { return e.prints(linesOf(block.Text)) }):
				t.Errorf("%s:%d: this is not what the example before it prints:\n%s", page, block.Line, block.Text)
			}
		}
	}
	for _, s := range all {
		for _, e := range s.examples {
			if !shown[s.path+e.name] {
				t.Errorf("%s: no page shows %s", s.path, e.name)
			}
		}
	}
}

// has reports whether a block is in the source, and gives the examples that have it. A whole
// program is shown whole. The parts of a block that leaves lines out are those of one function,
// in their order.
func (s source) has(block string) (examples []*example, isHere bool) {
	if strings.HasPrefix(block, "package ") {
		return nil, slices.Equal(linesOf(block), s.lines)
	}
	all := parts(block)
	line := 0
	if len(all) == 1 {
		line = s.find(all[0], 1, len(s.lines))
	} else {
		for _, d := range s.declared {
			if first := s.inOrder(all, d); first > 0 && (line == 0 || first < line) {
				line = first
			}
		}
	}
	if line == 0 {
		return nil, false
	}
	for i := range s.examples {
		e := &s.examples[i]
		if slices.ContainsFunc(e.of, func(d declaration) bool { return d.first <= line && line <= d.last }) {
			examples = append(examples, e)
		}
	}
	return examples, true
}

// inOrder gives the line of the first part when all of them stand in the declaration, one
// behind the other, and 0 otherwise.
func (s source) inOrder(all [][]string, in declaration) (first int) {
	from := in.first
	for i, part := range all {
		line := s.find(part, from, in.last)
		if line == 0 {
			return 0
		}
		if i == 0 {
			first = line
		}
		from = line + len(part)
	}
	return first
}

// prints reports whether these lines are the output of the example.
func (e *example) prints(lines []string) bool {
	if e.unordered {
		return slices.Equal(slices.Sorted(slices.Values(lines)), slices.Sorted(slices.Values(e.output)))
	}
	return slices.Equal(lines, e.output)
}

var (
	link    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	heading = regexp.MustCompile(`(?m)^#+ (.+)$`)
	code    = regexp.MustCompile("`([^`\n]+)`")
	dropped = regexp.MustCompile(`[^\p{L}\p{N} _-]`)
)

// pages are those of the guide, and the one that leads to it.
func pages(t *testing.T) []string {
	t.Helper()
	return append(filesUnder(t, "..", ".md"), filepath.Join(root, "README.md"))
}

// prose is a page with empty lines in the place of its blocks of code.
func prose(t *testing.T, page string) string {
	t.Helper()
	text, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	lines, isCode := linesOf(string(text)), false
	for i, line := range lines {
		isFence := strings.HasPrefix(line, "```")
		if isCode || isFence {
			lines[i] = ""
		}
		isCode = isCode != isFence
	}
	return strings.Join(lines, "\n")
}

// Every link of the guide leads to a file that is there, and to a heading of it.
func TestLinks(t *testing.T) {
	for _, page := range pages(t) {
		for _, found := range link.FindAllStringSubmatch(prose(t, page), -1) {
			target, anchor, _ := strings.Cut(found[1], "#")
			if strings.HasPrefix(target, "https://") {
				continue
			}
			file := page
			if target != "" {
				file = filepath.Join(filepath.Dir(page), filepath.FromSlash(target))
			}
			if _, err := os.Stat(file); err != nil {
				t.Errorf("%s: the link %s leads nowhere", page, found[1])
				continue
			}
			if anchor == "" {
				continue
			}
			isHeading := func(h []string) bool {
				name := dropped.ReplaceAllString(strings.ToLower(h[1]), "")
				return strings.ReplaceAll(name, " ", "-") == anchor
			}
			if !slices.ContainsFunc(heading.FindAllStringSubmatch(prose(t, file), -1), isHeading) {
				t.Errorf("%s: the link %s leads to no heading", page, found[1])
			}
		}
	}
}

// packages are those that the guide names.
var packages = []string{"shamir", "admin", "ddl", "migrate", "migration", "query", "quic", "receipt", "value"}

// names are the exported names of a package, those of members with their type: Client.Run.
func names(t *testing.T, name string) map[string]bool {
	t.Helper()
	directory := filepath.Join(root, name)
	if name == "shamir" {
		directory = root
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(directory, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declared := range file.Decls {
			switch declared := declared.(type) {
			case *ast.FuncDecl:
				all[receiver(declared)+declared.Name.Name] = true
			case *ast.GenDecl:
				for _, spec := range declared.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for _, one := range spec.Names {
							all[one.Name] = true
						}
					case *ast.TypeSpec:
						all[spec.Name.Name] = true
						if fields, isStruct := spec.Type.(*ast.StructType); isStruct {
							for _, field := range fields.Fields.List {
								for _, one := range field.Names {
									all[spec.Name.Name+"."+one.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}
	return all
}

// receiver is the type of a method with a dot behind it, and empty for a function.
func receiver(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return ""
	}
	of := function.Recv.List[0].Type
	if pointer, isPointer := of.(*ast.StarExpr); isPointer {
		of = pointer.X
	}
	if name, isName := of.(*ast.Ident); isName {
		return name.Name + "."
	}
	return ""
}

// word is a name without a package: a step of a builder, a field, or a code of the server.
var word = regexp.MustCompile(`^([A-Z]\w*|[a-z0-9]+_\w+)$`)

// others are words of the guide that are no names of the client: those of SQL, of Go, of the first
// steps and of the examples.
var others = strings.Fields("SELECT INSERT UPDATE DELETE JOIN CHECK REFERENCES MarshalText UnmarshalText IsZero PIN kdf_defaults Coloured Order by_email")

// Every name of the client that the text of the guide has is one: `query.Field`, or `Client.Run`
// and `ErrNotFound` for what belongs to the package shamir. A name alone, such as `OrderBy`, is a
// member of one of the packages, and `out_of_range` is a code of the server.
func TestNames(t *testing.T) {
	known, members := map[string]map[string]bool{}, map[string]bool{}
	for _, name := range packages {
		known[name] = names(t, name)
		for one := range known[name] {
			members[one[strings.LastIndex(one, ".")+1:]] = true
		}
	}
	// They have the codes with which a request is refused, those before that, and those of a job.
	var codes string
	for _, path := range []string{"internal/ids/naming/words.go", "internal/transport/link/link.go",
		"testdata/contract/docs/guide-docs/client-server-protocol-spec/wire-dictionary.json"} {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		codes += string(text)
	}
	unused := map[string]bool{}
	for _, name := range others {
		unused[name] = true
	}
	for _, page := range pages(t) {
		for i, line := range linesOf(prose(t, page)) {
			for _, found := range code.FindAllStringSubmatch(line, -1) {
				name, _, _ := strings.Cut(found[1], "(")
				from, member, isQualified := strings.Cut(name, ".")
				delete(unused, name)
				switch {
				case strings.ContainsAny(name, " /\"*"):
				case known[from] != nil && isQualified && !known[from][member]:
					t.Errorf("%s:%d: there is no `%s`", page, i+1, name)
				case known[from] == nil && (isQualified || strings.HasPrefix(name, "Err")) && ast.IsExported(from) && !known["shamir"][name]:
					t.Errorf("%s:%d: the package shamir has no `%s`", page, i+1, name)
				case word.MatchString(name) && !members[name] && !slices.Contains(others, name) && !strings.Contains(codes, `"`+name+`"`):
					t.Errorf("%s:%d: no package has a member `%s`, and the server no such code", page, i+1, name)
				}
			}
		}
	}
	for name := range unused {
		t.Errorf("`%s` is not in the guide any more", name)
	}
}

// The defaults of a client are those that the comments of its limits give.
func TestDefaults(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "options.go"), nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	comments := map[string]string{}
	ast.Inspect(file, func(node ast.Node) bool {
		if spec, isType := node.(*ast.TypeSpec); isType && spec.Name.Name == "Limits" {
			for _, field := range spec.Type.(*ast.StructType).Fields.List {
				for _, name := range field.Names {
					comments["`"+name.Name+"`"] = strings.Join(strings.Fields(field.Doc.Text()), " ")
				}
			}
		}
		return true
	})
	rows, err := guide.Rows(filepath.Join("..", "program", "limits.md"), "The limits of a client")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if comment := comments[row[0]]; !strings.Contains(comment, row[2]+" by default") {
			t.Errorf("the page says of %s %q, and its comment %q", row[0], row[2], comment)
		}
		delete(comments, row[0])
	}
	for name := range comments {
		t.Errorf("the page does not have %s", name)
	}
}

// The shop that the guide describes is the one of the examples.
func TestShop(t *testing.T) {
	rows, err := guide.Rows(filepath.Join("..", "README.md"), "The shop of the examples")
	if err != nil {
		t.Fatal(err)
	}
	var users, orders []string
	for _, user := range guide.Users {
		users = append(users, fmt.Sprintf("%v, %v, %v", user["name"], user["age"], user["email"]))
	}
	for _, order := range guide.Orders {
		orders = append(orders, fmt.Sprintf("%v of %v, %v, %v", order["number"], order["user"], order["total"], order["state"]))
	}
	want := [][]string{{"`users`", strings.Join(users, "; ")}, {"`orders`", strings.Join(orders, "; ")}, {"`products`, `notes`", "none"}}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("the page has %q, and the examples %q", rows, want)
	}
}
