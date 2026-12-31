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
	"strconv"
	"strings"
	"testing"
)

const exportedNamesSnapshot = "testdata/exported-names.txt"

var updateExportedNames = flag.Bool("update-exported-names", false, "rewrite the exported API names snapshot")

func TestExportedNamesSnapshot(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test source")
	}
	root := filepath.Dir(source)
	got, err := exportedNames(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, exportedNamesSnapshot)
	if *updateExportedNames {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v (refresh with go test -run '^TestExportedNamesSnapshot$' -args -update-exported-names)", err)
	}
	if normalizeExportedNames(string(want)) != normalizeExportedNames(got) {
		t.Fatalf("exported API names changed; review and refresh with go test -run '^TestExportedNamesSnapshot$' -args -update-exported-names")
	}
}

func TestExportedNamesDiscoversPublicPackages(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test source")
	}
	packages, err := discoverPublicPackages(filepath.Dir(source))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(packages))
	for _, pkg := range packages {
		got = append(got, pkg.name)
	}
	want := []string{".", "admin", "ddl", "migrate", "migration", "query", "quic", "receipt", "value"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("discovered public packages = %q, want %q", got, want)
	}
}

func TestExportedNamesPromotesPrivateEmbeddedMethods(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test source")
	}
	got, err := exportedNames(filepath.Dir(source))
	if err != nil {
		t.Fatal(err)
	}
	loginKeyFound := false
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, ".\tfield\tLoginKey\t") {
			loginKeyFound = true
			fields := strings.Split(strings.TrimPrefix(line, ".\tfield\tLoginKey\t"), ",")
			if !containsName(fields, "Account") || !containsName(fields, "AuthKey") {
				t.Errorf("LoginKey fields = %q, want Account and embedded AuthKey", fields)
			}
		}
	}
	if !loginKeyFound {
		t.Error("missing field group for LoginKey")
	}
	for _, check := range []struct {
		pkg, owner string
		methods    []string
	}{
		{"admin", "StartExportOp", []string{"Format", "Operation"}},
		{"admin", "ListActivityOp", []string{"Format", "Operation"}},
		{"admin", "Op", []string{"Format", "Operation"}},
		{"ddl", "CreateTableOp", []string{"Format", "MigrationStep", "Operation"}},
		{"ddl", "HashIndex", []string{"Format"}},
		{"ddl", "VectorIndex", []string{"Format"}},
		{"migration", "Step", []string{"Operation"}},
	} {
		key := strings.Join([]string{check.pkg, "method", check.owner}, "\t") + "\t"
		found := false
		for _, line := range strings.Split(got, "\n") {
			if !strings.HasPrefix(line, key) {
				continue
			}
			found = true
			methods := make(map[string]bool)
			for _, method := range strings.Split(strings.TrimPrefix(line, key), ",") {
				methods[method] = true
			}
			for _, method := range check.methods {
				if !methods[method] {
					t.Errorf("%s.%s is missing promoted method %s", check.pkg, check.owner, method)
				}
			}
			break
		}
		if !found {
			t.Errorf("missing method group for %s.%s", check.pkg, check.owner)
		}
	}
}

func containsName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

type exportedPackage struct {
	name  string
	dir   string
	files []string
}

func discoverPublicPackages(root string) ([]exportedPackage, error) {
	modules := []struct{ dir, name string }{
		{dir: root, name: "."},
		{dir: filepath.Join(root, "quic"), name: "quic"},
	}
	var packages []exportedPackage
	for _, module := range modules {
		if _, err := os.Stat(module.dir); err != nil {
			return nil, fmt.Errorf("read module %s: %w", module.name, err)
		}
		var visit func(dir, rel string) error
		visit = func(dir, rel string) error {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return fmt.Errorf("read package directory %s: %w", dir, err)
			}
			var files []string
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
					continue
				}
				files = append(files, filepath.Join(dir, name))
			}
			if len(files) > 0 {
				name := module.name
				if rel != "" {
					if name == "." {
						name = filepath.ToSlash(rel)
					} else {
						name += "/" + filepath.ToSlash(rel)
					}
				}
				packages = append(packages, exportedPackage{name: name, dir: dir, files: files})
			}
			for _, entry := range entries {
				if !entry.IsDir() || excludedPublicDirectory(entry.Name()) {
					continue
				}
				child := filepath.Join(dir, entry.Name())
				if child != module.dir {
					if _, err := os.Stat(filepath.Join(child, "go.mod")); err == nil {
						continue
					} else if !os.IsNotExist(err) {
						return fmt.Errorf("inspect module boundary %s: %w", child, err)
					}
				}
				childRel := entry.Name()
				if rel != "" {
					childRel = filepath.Join(rel, childRel)
				}
				if err := visit(child, childRel); err != nil {
					return err
				}
			}
			return nil
		}
		if err := visit(module.dir, ""); err != nil {
			return nil, err
		}
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].name < packages[j].name })
	return packages, nil
}

func excludedPublicDirectory(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "internal", "tests", "testdata", "docs", "examples", "example", "vendor":
		return true
	default:
		return false
	}
}

func exportedNames(root string) (string, error) {
	groups := make(map[string]map[string]struct{})
	add := func(pkg, kind, owner, name string) {
		for _, part := range strings.Split(name, ".") {
			if !token.IsExported(part) {
				return
			}
		}
		key := strings.Join([]string{pkg, kind, owner}, "\t")
		if groups[key] == nil {
			groups[key] = make(map[string]struct{})
		}
		groups[key][name] = struct{}{}
	}
	packages, err := discoverPublicPackages(root)
	if err != nil {
		return "", err
	}
	packagePaths := make(map[string]string, len(packages))
	packageNames := make(map[string]string, len(packages))
	modulePath, err := exportedModulePath(root)
	if err != nil {
		return "", err
	}
	for _, pkg := range packages {
		importPath := modulePath
		if pkg.name != "." {
			importPath += "/" + pkg.name
		}
		packagePaths[importPath] = pkg.name
		file, err := parser.ParseFile(token.NewFileSet(), pkg.files[0], nil, 0)
		if err != nil {
			return "", fmt.Errorf("parse package %s: %w", pkg.name, err)
		}
		packageNames[pkg.name] = file.Name.Name
	}
	allEmbedded := make(map[string][]string)
	allMethods := make(map[string]map[string]struct{})
	allDeclaredTypes := make(map[string]bool)
	var allPublicTypes []string
	for _, pkg := range packages {
		embedded := make(map[string][]string)
		methods := make(map[string]map[string]struct{})
		publicTypes := make(map[string]bool)
		declaredTypes := make(map[string]bool)
		for _, source := range pkg.files {
			file, err := parser.ParseFile(token.NewFileSet(), source, nil, 0)
			if err != nil {
				return "", fmt.Errorf("parse %s/%s: %w", pkg.name, filepath.Base(source), err)
			}
			imports := make(map[string]string)
			for _, spec := range file.Imports {
				importPath, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return "", fmt.Errorf("parse import in %s/%s: %w", pkg.name, filepath.Base(source), err)
				}
				if importedPackage, ok := packagePaths[importPath]; ok {
					alias := packageNames[importedPackage]
					if spec.Name != nil {
						alias = spec.Name.Name
					}
					imports[alias] = importedPackage
				}
			}
			for _, decl := range file.Decls {
				switch decl := decl.(type) {
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						switch spec := spec.(type) {
						case *ast.ValueSpec:
							for _, ident := range spec.Names {
								if ident.IsExported() {
									add(pkg.name, strings.ToLower(decl.Tok.String()), "", ident.Name)
								}
							}
						case *ast.TypeSpec:
							declaredTypes[spec.Name.Name] = true
							if spec.Name.IsExported() {
								publicTypes[spec.Name.Name] = true
								add(pkg.name, "type", "", spec.Name.Name)
							}
							if typ, ok := spec.Type.(*ast.StructType); ok {
								for _, field := range typ.Fields.List {
									if len(field.Names) == 0 {
										if ref := embeddedTypeRef(field.Type, pkg.name, imports); ref != "" {
											embedded[spec.Name.Name] = append(embedded[spec.Name.Name], ref)
										}
									}
								}
								if spec.Name.IsExported() {
									collectStructFields(add, pkg.name, spec.Name.Name, typ, "")
								}
							} else if typ, ok := spec.Type.(*ast.InterfaceType); ok {
								for _, field := range typ.Methods.List {
									if len(field.Names) == 0 {
										if ref := embeddedTypeRef(field.Type, pkg.name, imports); ref != "" {
											embedded[spec.Name.Name] = append(embedded[spec.Name.Name], ref)
										}
										continue
									}
									for _, name := range field.Names {
										if methods[spec.Name.Name] == nil {
											methods[spec.Name.Name] = make(map[string]struct{})
										}
										methods[spec.Name.Name][name.Name] = struct{}{}
										if spec.Name.IsExported() {
											add(pkg.name, "member", spec.Name.Name, name.Name)
										}
									}
								}
							}
						}
					}
				case *ast.FuncDecl:
					if decl.Recv == nil {
						if decl.Name.IsExported() {
							add(pkg.name, "func", "", decl.Name.Name)
						}
						continue
					}
					if len(decl.Recv.List) == 0 || !decl.Name.IsExported() {
						continue
					}
					recv := embeddedName(decl.Recv.List[0].Type)
					if recv == "" {
						continue
					}
					if methods[recv] == nil {
						methods[recv] = make(map[string]struct{})
					}
					methods[recv][decl.Name.Name] = struct{}{}
					if token.IsExported(recv) {
						add(pkg.name, "method", recv, decl.Name.Name)
					}
				}
			}
		}
		for owner, nested := range embedded {
			allEmbedded[pkg.name+"\t"+owner] = append(allEmbedded[pkg.name+"\t"+owner], nested...)
		}
		for owner, names := range methods {
			key := pkg.name + "\t" + owner
			if allMethods[key] == nil {
				allMethods[key] = make(map[string]struct{})
			}
			for name := range names {
				allMethods[key][name] = struct{}{}
			}
		}
		for owner := range declaredTypes {
			allDeclaredTypes[pkg.name+"\t"+owner] = true
		}
		for owner := range publicTypes {
			allPublicTypes = append(allPublicTypes, pkg.name+"\t"+owner)
		}
	}
	for _, owner := range allPublicTypes {
		ownerPackage, ownerName, _ := strings.Cut(owner, "\t")
		seen := make(map[string]bool)
		var promote func(string)
		promote = func(embeddedType string) {
			if !allDeclaredTypes[embeddedType] || seen[embeddedType] {
				return
			}
			seen[embeddedType] = true
			for method := range allMethods[embeddedType] {
				add(ownerPackage, "method", ownerName, method)
			}
			for _, nested := range allEmbedded[embeddedType] {
				promote(nested)
			}
		}
		for _, embeddedType := range allEmbedded[owner] {
			promote(embeddedType)
		}
	}
	return serializeExportedGroups(groups), nil
}

func exportedModulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read module path: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("go.mod has no module path")
}

func embeddedTypeRef(expr ast.Expr, pkg string, imports map[string]string) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return pkg + "\t" + expr.Name
	case *ast.SelectorExpr:
		if qualifier, ok := expr.X.(*ast.Ident); ok {
			if importedPackage, ok := imports[qualifier.Name]; ok {
				return importedPackage + "\t" + expr.Sel.Name
			}
		}
	case *ast.StarExpr:
		return embeddedTypeRef(expr.X, pkg, imports)
	case *ast.IndexExpr:
		return embeddedTypeRef(expr.X, pkg, imports)
	case *ast.IndexListExpr:
		return embeddedTypeRef(expr.X, pkg, imports)
	case *ast.ParenExpr:
		return embeddedTypeRef(expr.X, pkg, imports)
	}
	return ""
}

func collectStructFields(add func(pkg, kind, owner, name string), pkg, owner string, typ *ast.StructType, prefix string) {
	for _, field := range typ.Fields.List {
		if len(field.Names) == 0 {
			if name := embeddedName(field.Type); token.IsExported(name) {
				if prefix != "" {
					name = prefix + "." + name
				}
				add(pkg, "field", owner, name)
			}
			continue
		}
		for _, name := range field.Names {
			if !name.IsExported() {
				continue
			}
			fullName := name.Name
			if prefix != "" {
				fullName = prefix + "." + name.Name
			}
			add(pkg, "field", owner, fullName)
			if nested := inlineStruct(field.Type); nested != nil {
				collectStructFields(add, pkg, owner, nested, fullName)
			}
		}
	}
}

func inlineStruct(expr ast.Expr) *ast.StructType {
	switch expr := expr.(type) {
	case *ast.StructType:
		return expr
	case *ast.StarExpr:
		return inlineStruct(expr.X)
	case *ast.ArrayType:
		return inlineStruct(expr.Elt)
	case *ast.ParenExpr:
		return inlineStruct(expr.X)
	default:
		return nil
	}
}

func embeddedName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.StarExpr:
		return embeddedName(expr.X)
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.IndexExpr:
		return embeddedName(expr.X)
	case *ast.IndexListExpr:
		return embeddedName(expr.X)
	case *ast.ParenExpr:
		return embeddedName(expr.X)
	default:
		return ""
	}
}

func serializeExportedGroups(groups map[string]map[string]struct{}) string {
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out strings.Builder
	for _, key := range keys {
		names := make([]string, 0, len(groups[key]))
		for name := range groups[key] {
			names = append(names, name)
		}
		sort.Strings(names)
		out.WriteString(key)
		out.WriteByte('\t')
		out.WriteString(strings.Join(names, ","))
		out.WriteByte('\n')
	}
	return out.String()
}

func normalizeExportedNames(snapshot string) string {
	lines := strings.Split(strings.ReplaceAll(snapshot, "\r\n", "\n"), "\n")
	canonical := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			canonical = append(canonical, line)
		}
	}
	sort.Strings(canonical)
	return strings.Join(canonical, "\n")
}
