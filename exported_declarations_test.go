package shamir

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var updateExportedDeclarations = flag.Bool("update-exported-declarations", false, "rewrite the exported API declaration snapshots")

var exportedDeclarationSnapshots = map[string]string{
	"root":    "testdata/api/root.txt",
	"admin":   "testdata/api/admin.txt",
	"ddl":     "testdata/api/ddl.txt",
	"query":   "testdata/api/query.txt",
	"receipt": "testdata/api/receipt.txt",
	"others":  "testdata/api/others.txt",
}

func TestExportedDeclarationsSnapshot(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test source")
	}
	root := filepath.Dir(source)
	got, err := exportedDeclarations(root)
	if err != nil {
		t.Fatal(err)
	}
	got["root"] += fmt.Sprintf("shamir values KeepActiveKeys=%d RevokeActiveKeys=%d ChangePut=%d ChangeDelete=%d EventChange=%d EventReady=%d EventDelivery=%d OutcomeUnknown=%d NotApplied=%d Applied=%d\n",
		KeepActiveKeys, RevokeActiveKeys, ChangePut, ChangeDelete, EventChange, EventReady, EventDelivery, OutcomeUnknown, NotApplied, Applied)
	for _, snapshot := range []string{"root", "admin", "ddl", "query", "receipt", "others"} {
		path := filepath.Join(root, exportedDeclarationSnapshots[snapshot])
		if *updateExportedDeclarations {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("create snapshot directory: %v", err)
			}
			if err := os.WriteFile(path, []byte(got[snapshot]), 0o644); err != nil {
				t.Fatalf("write %s snapshot: %v", snapshot, err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s snapshot: %v (refresh with go test -run '^TestExportedDeclarationsSnapshot$' -args -update-exported-declarations)", snapshot, err)
		}
		if !sameDeclarationLines(string(want), got[snapshot]) {
			t.Errorf("%s exported declarations changed; review and refresh with go test -run '^TestExportedDeclarationsSnapshot$' -args -update-exported-declarations", snapshot)
		}
	}
}

func TestExportedDeclarationsCaptureBreakingChanges(t *testing.T) {
	source := `package sample

type Public struct {
	Field string ` + "`json:\"field,omitempty\"`" + ` // removed from the declaration text
	hidden int
}

type Sealed interface {
	sealed()
}

type private struct{}

func PublicFunc[T ~int](x T) T { return x }
func (p private) Exposed(v string) (out string) { return v }
func (p private) hidden() {}
func hidden() {}

const (
	PublicConst = "a // literal"
	hiddenConst = 2
)

var PublicVar, hiddenVar = 1, 2
`
	got, err := declarationsFromSource("snippet.go", source)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`sample const ( PublicConst = "a // literal" hiddenConst = 2 )`,
		"sample type Public struct { Field string `json:\"field,omitempty\"` }",
		"sample func PublicFunc[T ~int](x T) T",
		"sample type Sealed interface { sealed() }",
		"sample var PublicVar, hiddenVar = 1, 2",
	}
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("declarations = %q, want %q", got, want)
	}
}

func TestExportedDeclarationsIgnorePrivateChurn(t *testing.T) {
	first := `package sample

type private struct { hidden int }
type isolated struct{}
func (isolated) NotPromoted() {}
type Visible struct { PublicField int }
type Public struct { Field string; Visible; private; secret int }
type Empty struct { hidden int }
func (private) Exposed() {}
func (private) hidden() {}
type Sealed interface { sealed(); PublicMethod() }
`
	second := `package sample

type private struct { changed string }
type isolated struct{ otherPrivate string }
func (isolated) NotPromoted() {}
type Visible struct { PublicField int }
type Public struct { Field string; Visible; private; anotherSecret bool }
type Empty struct { otherPrivate bool }
func (private) Exposed() {}
func (private) hidden() {}
type Sealed interface { sealed(); PublicMethod() }
`
	gotFirst, err := declarationsFromSource("snippet.go", first)
	if err != nil {
		t.Fatal(err)
	}
	gotSecond, err := declarationsFromSource("snippet.go", second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(gotFirst, "\n") != strings.Join(gotSecond, "\n") {
		t.Fatalf("private churn changed declarations: first %q, second %q", gotFirst, gotSecond)
	}
	want := []string{
		"sample func (private) Exposed()",
		"sample type Empty struct {}",
		"sample type Public struct { Field string Visible }",
		"sample type Sealed interface { sealed(); PublicMethod() }",
		"sample type Visible struct { PublicField int }",
	}
	sort.Strings(want)
	if strings.Join(gotFirst, "\n") != strings.Join(want, "\n") {
		t.Fatalf("declarations = %q, want %q", gotFirst, want)
	}
	packageSources := []declarationSource{
		{filename: "public.go", source: "package sample\ntype Public struct { private }\n"},
		{filename: "private.go", source: "package sample\ntype private struct{}\nfunc (private) Exposed() {}\n"},
	}
	promoted, err := promotedPrivateReceiverTypes(packageSources)
	if err != nil {
		t.Fatal(err)
	}
	packageDeclarations, err := declarationsFromSourceWithPromotedPrivateTypes(packageSources[1].filename, packageSources[1].source, promoted)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sample func (private) Exposed()"}; strings.Join(packageDeclarations, "\n") != strings.Join(want, "\n") {
		t.Fatalf("package-wide promoted declarations = %q, want %q", packageDeclarations, want)
	}
}

func exportedDeclarations(root string) (map[string]string, error) {
	packages, err := discoverPublicPackages(root)
	if err != nil {
		return nil, err
	}
	lines := map[string][]string{
		"root": {}, "admin": {}, "ddl": {}, "query": {}, "receipt": {}, "others": {},
	}
	for _, pkg := range packages {
		group := "others"
		switch pkg.name {
		case ".":
			group = "root"
		case "admin", "ddl", "query", "receipt":
			group = pkg.name
		}
		var sources []declarationSource
		for _, path := range pkg.files {
			contents, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", path, err)
			}
			sources = append(sources, declarationSource{filename: path, source: string(contents)})
		}
		promotedPrivateTypes, err := promotedPrivateReceiverTypes(sources)
		if err != nil {
			return nil, err
		}
		for _, source := range sources {
			declarations, err := declarationsFromSourceWithPromotedPrivateTypes(source.filename, source.source, promotedPrivateTypes)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", source.filename, err)
			}
			lines[group] = append(lines[group], declarations...)
		}
	}
	result := make(map[string]string, len(lines))
	for group, entries := range lines {
		sort.Strings(entries)
		if len(entries) > 0 {
			result[group] = strings.Join(entries, "\n") + "\n"
		} else {
			result[group] = ""
		}
	}
	return result, nil
}

type declarationSource struct {
	filename string
	source   string
}

func promotedPrivateReceiverTypes(sources []declarationSource) (map[string]bool, error) {
	embedded := make(map[string][]string)
	var publicRoots []string
	for _, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), source.filename, source.source, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", source.filename, err)
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, rawSpec := range group.Specs {
				spec, ok := rawSpec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				structType, ok := spec.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range structType.Fields.List {
					if len(field.Names) == 0 {
						if name := embeddedName(field.Type); name != "" {
							embedded[spec.Name.Name] = append(embedded[spec.Name.Name], name)
						}
					}
				}
				if spec.Name.IsExported() {
					publicRoots = append(publicRoots, spec.Name.Name)
				}
			}
		}
	}
	reachable := make(map[string]bool)
	var visit func(string)
	visit = func(name string) {
		if reachable[name] {
			return
		}
		reachable[name] = true
		for _, child := range embedded[name] {
			visit(child)
		}
	}
	for _, name := range publicRoots {
		visit(name)
	}
	return reachable, nil
}

func receiverIsExported(receiver *ast.FieldList) bool {
	if receiver == nil || len(receiver.List) == 0 {
		return true
	}
	return token.IsExported(embeddedName(receiver.List[0].Type))
}

func privateReceiverIsPromoted(receiver *ast.FieldList, promoted map[string]bool) bool {
	if receiver == nil || len(receiver.List) == 0 {
		return false
	}
	name := embeddedName(receiver.List[0].Type)
	return name != "" && !token.IsExported(name) && promoted[name]
}

func publicStructDeclaration(packageClause, source string, fileToken *token.File, spec *ast.TypeSpec, structType *ast.StructType) string {
	var fields []string
	for _, field := range structType.Fields.List {
		startOffset := fileToken.Offset(field.Pos())
		endOffset := fileToken.Offset(field.End())
		if startOffset < 0 || endOffset < startOffset || endOffset > len(source) {
			continue
		}
		fieldText := normalizeDeclaration(source[startOffset:endOffset])
		if len(field.Names) == 0 {
			if name := embeddedName(field.Type); token.IsExported(name) {
				fields = append(fields, fieldText)
			}
			continue
		}
		typeStart := fileToken.Offset(field.Type.Pos())
		typeEnd := fileToken.Offset(field.Type.End())
		if typeStart < 0 || typeEnd < typeStart || typeEnd > len(source) {
			continue
		}
		typeText := normalizeDeclaration(source[typeStart:typeEnd])
		tag := ""
		if field.Tag != nil {
			tagStart := fileToken.Offset(field.Tag.Pos())
			tagEnd := fileToken.Offset(field.Tag.End())
			if tagStart >= 0 && tagEnd >= tagStart && tagEnd <= len(source) {
				tag = " " + normalizeDeclaration(source[tagStart:tagEnd])
			}
		}
		var names []string
		for _, name := range field.Names {
			if name.IsExported() {
				names = append(names, name.Name)
			}
		}
		if len(names) > 0 {
			fields = append(fields, strings.Join(names, ", ")+" "+typeText+tag)
		}
	}
	header := "type " + spec.Name.Name
	if spec.TypeParams != nil {
		start := fileToken.Offset(spec.TypeParams.Pos())
		end := fileToken.Offset(spec.TypeParams.End())
		if start >= 0 && end >= start && end <= len(source) {
			header += normalizeDeclaration(source[start:end])
		}
	}
	if spec.Assign.IsValid() {
		header += " ="
	}
	line := packageClause + " " + header + " struct {"
	if len(fields) == 0 {
		return line + "}"
	}
	return line + " " + strings.Join(fields, " ") + " }"
}

func declarationsFromSource(filename, source string) ([]string, error) {
	promotedPrivateTypes, err := promotedPrivateReceiverTypes([]declarationSource{{filename: filename, source: source}})
	if err != nil {
		return nil, err
	}
	return declarationsFromSourceWithPromotedPrivateTypes(filename, source, promotedPrivateTypes)
}

func declarationsFromSourceWithPromotedPrivateTypes(filename, source string, promotedPrivateTypes map[string]bool) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, source, 0)
	if err != nil {
		return nil, err
	}
	fileToken := fset.File(file.Pos())
	if fileToken == nil {
		return nil, fmt.Errorf("missing token file for %s", filename)
	}
	packageClause := file.Name.Name
	var lines []string
	appendSource := func(start, end token.Pos) {
		startOffset := fileToken.Offset(start)
		endOffset := fileToken.Offset(end)
		if startOffset < 0 || endOffset < startOffset || endOffset > len(source) {
			return
		}
		decl := normalizeDeclaration(source[startOffset:endOffset])
		if decl != "" {
			lines = append(lines, packageClause+" "+decl)
		}
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Name.IsExported() && (decl.Recv == nil || receiverIsExported(decl.Recv) || privateReceiverIsPromoted(decl.Recv, promotedPrivateTypes)) {
				end := decl.End()
				if decl.Body != nil {
					end = decl.Body.Lbrace
				}
				appendSource(decl.Pos(), end)
			}
		case *ast.GenDecl:
			switch decl.Tok {
			case token.TYPE:
				for _, rawSpec := range decl.Specs {
					spec, ok := rawSpec.(*ast.TypeSpec)
					if !ok || !spec.Name.IsExported() {
						continue
					}
					if structType, ok := spec.Type.(*ast.StructType); ok && !spec.Assign.IsValid() {
						lines = append(lines, publicStructDeclaration(packageClause, source, fileToken, spec, structType))
						continue
					}
					if len(decl.Specs) == 1 {
						appendSource(decl.Pos(), decl.End())
						continue
					}
					startOffset := fileToken.Offset(spec.Pos())
					endOffset := fileToken.Offset(spec.End())
					if startOffset >= 0 && endOffset >= startOffset && endOffset <= len(source) {
						declText := normalizeDeclaration("type " + source[startOffset:endOffset])
						if declText != "" {
							lines = append(lines, packageClause+" "+declText)
						}
					}
				}
			case token.CONST, token.VAR:
				if genDeclHasExportedValue(decl) {
					appendSource(decl.Pos(), decl.End())
				}
			}
		}
	}
	sort.Strings(lines)
	return lines, nil
}

func genDeclHasExportedValue(decl *ast.GenDecl) bool {
	for _, rawSpec := range decl.Specs {
		spec, ok := rawSpec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, name := range spec.Names {
			if name.IsExported() {
				return true
			}
		}
	}
	return false
}

func normalizeDeclaration(source string) string {
	var result strings.Builder
	result.Grow(len(source))
	quote := byte(0)
	inBlockComment := false
	pendingSpace := false
	for i := 0; i < len(source); {
		current := source[i]
		if quote != 0 {
			result.WriteByte(current)
			i++
			if quote != '`' && current == '\\' && i < len(source) {
				result.WriteByte(source[i])
				i++
			} else if current == quote {
				quote = 0
			}
			continue
		}
		if inBlockComment {
			if current == '*' && i+1 < len(source) && source[i+1] == '/' {
				result.WriteString("*/")
				i += 2
				inBlockComment = false
				continue
			}
		}
		if !inBlockComment && current == '/' && i+1 < len(source) {
			next := source[i+1]
			if next == '/' {
				pendingSpace = result.Len() > 0
				i += 2
				for i < len(source) && source[i] != '\n' && source[i] != '\r' {
					i++
				}
				continue
			}
			if next == '*' {
				inBlockComment = true
			}
		}
		if !inBlockComment && (current == '"' || current == '\'' || current == '`') {
			if pendingSpace && result.Len() > 0 {
				result.WriteByte(' ')
			}
			pendingSpace = false
			quote = current
			result.WriteByte(current)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(source[i:])
		if unicode.IsSpace(r) {
			pendingSpace = result.Len() > 0
			i += size
			continue
		}
		if pendingSpace && result.Len() > 0 {
			result.WriteByte(' ')
		}
		pendingSpace = false
		result.WriteString(source[i : i+size])
		i += size
	}
	return result.String()
}

func sameDeclarationLines(a, b string) bool {
	normalize := func(text string) []string {
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.TrimSuffix(text, "\n")
		if text == "" {
			return nil
		}
		lines := strings.Split(text, "\n")
		sort.Strings(lines)
		return lines
	}
	return strings.Join(normalize(a), "\n") == strings.Join(normalize(b), "\n")
}
