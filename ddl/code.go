package ddl

import (
	"encoding/base64"
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// Code is what a function or a validator runs: a Module or a Source.
type Code struct {
	// member is `wasm` or `source`, language what the server calls it.
	member, language string
	text             form.Hidden[string]
	err              error
}

// Module is a compiled WebAssembly module, the bytes of a `.wasm` file. Uploading one takes
// a superuser.
func Module(wasm []byte) Code {
	code := Code{member: "wasm", language: "wasm", text: form.Hide(base64.StdEncoding.EncodeToString(wasm))}
	if len(wasm) == 0 {
		code.err = form.In(form.Refuse("the module is empty"), "Module")
	}
	return code
}

// Source is a text in the language `shamir`, which the server compiles. It takes no other
// one: Rust is built into a module first.
func Source(text string) Code {
	code := Code{member: "source", language: "shamir", text: form.Hide(text), err: form.In(form.Text(text), "Source")}
	if text == "" {
		code.err = form.In(form.Refuse("the source is empty"), "Source")
	}
	return code
}

// Format shows which of the two it is, and nothing of the code.
func (c Code) Format(state fmt.State, _ rune) { form.Show(state, "ddl.Code", c.member) }

// put adds the code to an operation or a part of one.
func (c Code) put(made draft.Object) draft.Object {
	if c.member == "" {
		return made.Note(form.Refuse("the code is empty: it is made by Module or Source"), "code")
	}
	return made.Note(c.err).Set(c.member, c.text.Get()).Set("lang", c.language)
}

// Optimization says when the server compiles a module a second time, for speed.
type Optimization string

// The ways to optimize.
const (
	// OptimizeAuto does it once the function is called often. It is what a function has by
	// itself.
	OptimizeAuto Optimization = "auto"
	// OptimizeNow does it at once.
	OptimizeNow Optimization = "now"
	// OptimizeNever keeps the fast compilation.
	OptimizeNever Optimization = "never"
)

func (o Optimization) part() form.Part {
	return draft.OneOf(o, OptimizeAuto, OptimizeNow, OptimizeNever)
}

// Visibility says who may call a function at first; its mode decides later.
type Visibility string

// The kinds of visibility.
const (
	// Private is for its owner. It is what a function has by itself.
	Private Visibility = "private"
	// Public is for everybody.
	Public Visibility = "public"
)

// Security says with whose rights a function runs.
type Security string

// The kinds of security.
const (
	// Invoker is whoever calls it. It is what a function has by itself.
	Invoker Security = "invoker"
	// Definer is its owner: the function reaches data that its callers do not.
	Definer Security = "definer"
)

// CreateFunctionOp is the operation that CreateFunction makes.
type CreateFunctionOp struct {
	operation
	step
}

// CreateFunction stores a function under a name, which may lead through folders:
// `reports/daily/sum`. It belongs to the server, not to a database.
//
// It needs Confirm with Replace, with Security(Definer) and with SecretGrants, and a
// migration takes none of these three.
func CreateFunction(name string, code Code) CreateFunctionOp {
	made := draft.Operation("ddl.CreateFunctionOp", "CreateFunction",
		"create_function", "source", "wasm", "replace", "visibility", "security", "secret_grants", "net_grants", "lang",
		"optimize", "hmac",
	)
	return CreateFunctionOp{operation: operation{code.put(made.Named("create_function", name, "a function").Set("replace", false))}}
}

// Replace overwrites the function that has the name already. Without it that is an error.
func (op CreateFunctionOp) Replace() CreateFunctionOp {
	op.made = op.made.Set("replace", true)
	return op
}

// Visibility says who may call it at first.
func (op CreateFunctionOp) Visibility(visibility Visibility) CreateFunctionOp {
	op.made = op.made.Put("visibility", draft.OneOf(visibility, Private, Public), "Visibility")
	return op
}

// Security says with whose rights it runs.
func (op CreateFunctionOp) Security(security Security) CreateFunctionOp {
	op.made = op.made.Put("security", draft.OneOf(security, Invoker, Definer), "Security")
	return op
}

// SecretGrants lets the function read these environment variables of the server.
func (op CreateFunctionOp) SecretGrants(names ...string) CreateFunctionOp {
	op.made = op.made.Append("secret_grants", draft.Names(names, "a secret"), "SecretGrants")
	return op
}

// NetGrants lets the function reach these hosts, as far as the server allows them at all.
// Without it the function has no network.
func (op CreateFunctionOp) NetGrants(hosts ...string) CreateFunctionOp {
	op.made = op.made.Append("net_grants", draft.Names(hosts, "a host"), "NetGrants")
	return op
}

// Optimize says when the module is compiled for speed.
func (op CreateFunctionOp) Optimize(how Optimization) CreateFunctionOp {
	op.made = op.made.Put("optimize", how.part(), "Optimize")
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op CreateFunctionOp) Confirm() CreateFunctionOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// CheckFunctionOp looks at the code of a function without storing it.
type CheckFunctionOp struct {
	operation
	step
	checked draft.Object
}

// CheckFunction says whether the server would take this code.
func CheckFunction(code Code) CheckFunctionOp {
	return CheckFunctionOp{checked: code.put(draft.Part("ddl.CheckFunctionOp", "lang", "wasm", "source", "optimize"))}.check()
}

func (op CheckFunctionOp) check() CheckFunctionOp {
	op.made = draft.Operation("ddl.CheckFunctionOp", "CheckFunction", "check_function").Put("check_function", op.checked.Part())
	return op
}

// Optimize checks what the module needs to be compiled in this way.
func (op CheckFunctionOp) Optimize(how Optimization) CheckFunctionOp {
	op.checked = op.checked.Put("optimize", how.part(), "Optimize")
	return op.check()
}

// AlterFunctionOp changes how a function is compiled.
type AlterFunctionOp struct {
	operation
	step
}

// AlterFunction changes when a function is compiled for speed. Anything else is changed
// by CreateFunction with Replace.
func AlterFunction(name string, how Optimization) AlterFunctionOp {
	made := draft.Operation("ddl.AlterFunctionOp", "AlterFunction", "alter_function", "optimize")
	return AlterFunctionOp{operation: operation{made.Named("alter_function", name, "a function").Put("optimize", how.part(), "how")}}
}

// DropFunctionOp is the operation that DropFunction makes. It needs Confirm.
type DropFunctionOp struct{ operation }

// DropFunction removes a function. It needs Confirm.
func DropFunction(name string) DropFunctionOp {
	made := draft.Operation("ddl.DropFunctionOp", "DropFunction", "drop_function", "if_exists", "hmac")
	return DropFunctionOp{operation{made.Named("drop_function", name, "a function")}}
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropFunctionOp) IfExists() DropFunctionOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropFunctionOp) Confirm() DropFunctionOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameCodeOp gives a function or a validator another name.
type RenameCodeOp struct {
	operation
	step
}

func renamedCode(call, member, from, to, what string) RenameCodeOp {
	made := draft.Operation("ddl.RenameCodeOp", call, member, "to").Named(member, from, what)
	return RenameCodeOp{operation: operation{made.Put("to", draft.Name(to, what), "to")}}
}

// RenameFunction gives a function another name.
func RenameFunction(from, to string) RenameCodeOp {
	return renamedCode("RenameFunction", "rename_function", from, to, "a function")
}

// DescribeFunction tells of a function: its language, its hash and how it is compiled.
func DescribeFunction(name string) Op {
	return Op{operation{newOp("DescribeFunction", "describe_function").Named("describe_function", name, "a function")}}
}

// ExportFunction gives the module and the source of a function back.
func ExportFunction(name string) Op {
	return Op{operation{newOp("ExportFunction", "export_function").Named("export_function", name, "a function")}}
}

// ListFunctions lists all functions.
func ListFunctions() Op {
	return Op{operation{newOp("ListFunctions", "list").Set("list", "functions")}}
}

// ListFunctionsIn lists the functions of a folder and of those inside of it:
// ListFunctionsIn("reports/daily").
func ListFunctionsIn(folder string) Op {
	made := newOp("ListFunctionsIn", "list", "folder").Set("list", "functions")
	return Op{operation{inFolder(made, "folder", folder)}}
}

// inFolder gives an operation the path of a folder as one text.
func inFolder(made draft.Object, member, path string) draft.Object {
	return made.Note(draft.Folder(path).Err).Set(member, path)
}

// CreateFunctionFolder makes a folder for functions: CreateFunctionFolder("reports/daily").
func CreateFunctionFolder(path string) Op {
	return Op{operation{newOp("CreateFunctionFolder", "create_function_folder").Put("create_function_folder", draft.Folder(path))}}
}

// RenameFunctionFolder gives a folder another path. What is in it moves along.
func RenameFunctionFolder(from, to string) Op {
	made := newOp("RenameFunctionFolder", "rename_function_folder", "to")
	return Op{operation{made.Put("rename_function_folder", draft.Folder(from), "from").Put("to", draft.Folder(to), "to")}}
}

// ListFunctionFolders lists all folders of functions.
func ListFunctionFolders() Op {
	return Op{operation{newOp("ListFunctionFolders", "list").Set("list", "function_folders")}}
}

// ListFunctionFoldersIn lists the folders inside of another one:
// ListFunctionFoldersIn("reports").
func ListFunctionFoldersIn(parent string) Op {
	made := newOp("ListFunctionFoldersIn", "list", "parent").Set("list", "function_folders")
	return Op{operation{inFolder(made, "parent", parent)}}
}

// CreateValidatorOp is the operation that CreateValidator makes.
type CreateValidatorOp struct {
	operation
	step
}

// CreateValidator stores a validator, a function that sees a write before it is stored and
// can refuse it. It does nothing until BindValidator attaches it to a table. With Replace
// it needs Confirm.
func CreateValidator(name string, code Code) CreateValidatorOp {
	made := draft.Operation("ddl.CreateValidatorOp", "CreateValidator", "create_validator", "source", "wasm", "replace", "hmac", "lang")
	return CreateValidatorOp{operation: operation{code.put(made.Named("create_validator", name, "a validator").Set("replace", false))}}
}

// Replace overwrites the validator that has the name already; the tables stay bound to it.
// Without it that is an error. A migration does not take it.
func (op CreateValidatorOp) Replace() CreateValidatorOp {
	op.made = op.made.Set("replace", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op CreateValidatorOp) Confirm() CreateValidatorOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// DropValidatorOp is the operation that DropValidator makes. It needs Confirm.
type DropValidatorOp struct{ operation }

// DropValidator removes a validator. It needs Confirm, and UnbindValidator before it for
// every table that has it.
func DropValidator(name string) DropValidatorOp {
	made := draft.Operation("ddl.DropValidatorOp", "DropValidator", "drop_validator", "if_exists", "hmac")
	return DropValidatorOp{operation{made.Named("drop_validator", name, "a validator")}}
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropValidatorOp) IfExists() DropValidatorOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropValidatorOp) Confirm() DropValidatorOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameValidator gives a validator another name.
func RenameValidator(from, to string) RenameCodeOp {
	return renamedCode("RenameValidator", "rename_validator", from, to, "a validator")
}

// ListValidators lists all validators of the server.
func ListValidators() Op {
	return Op{operation{newOp("ListValidators", "list").Set("list", "validators")}}
}

// WriteKind is a kind of write that a validator sees.
type WriteKind string

// The kinds of a write.
const (
	Inserts WriteKind = "insert"
	Updates WriteKind = "update"
	Upserts WriteKind = "upsert"
	Deletes WriteKind = "delete"
)

// The priorities that a validator can have. Those outside are for the server.
const (
	minPriority = 1000
	maxPriority = 9999
)

// BindValidatorOp attaches a validator to a table.
type BindValidatorOp struct{ operation }

// BindValidator lets a validator see these kinds of writes to a table of a database. Of
// several validators the one with the lowest priority, from 1000 to 9999, is asked first.
// Binding one again changes its priority and its kinds. A migration cannot do it.
func BindValidator(name, db, table string, priority uint16, writes ...WriteKind) BindValidatorOp {
	made := draft.Operation("ddl.BindValidatorOp", "BindValidator", "bind_validator", "db", "repo", "table", "ops", "priority")
	made = boundTo(made.Named("bind_validator", name, "a validator"), db, table)
	kinds := form.Part{Tree: make([]any, len(writes))}
	for i, kind := range writes {
		part := draft.OneOf(kind, Inserts, Updates, Upserts, Deletes)
		if part.Err != nil {
			kinds.Err = form.In(part.Err, form.Item("kind", i))
			break
		}
		kinds.Tree.([]any)[i] = part.Tree
	}
	if len(writes) == 0 {
		kinds.Err = form.Refuse("it sees no kind of write")
	}
	made = made.Put("ops", kinds, "writes").Set("priority", uint64(priority))
	if priority < minPriority || priority > maxPriority {
		made = made.Note(form.Refuse("it is from %d to %d, not %d", minPriority, maxPriority, priority), "priority")
	}
	return BindValidatorOp{operation{made}}
}

func boundTo(made draft.Object, db, table string) draft.Object {
	return made.Put("db", draft.Name(db, "a database"), "db").Set("repo", mainRepo).Put("table", draft.Name(table, "a table"), "table")
}

// Repo takes the table of this name in another repository.
func (op BindValidatorOp) Repo(name string) BindValidatorOp {
	op.made = inRepo(op.made, name)
	return op
}

// UnbindValidatorOp takes a validator off a table.
type UnbindValidatorOp struct {
	operation
	step
}

// UnbindValidator takes a validator off a table of a database.
func UnbindValidator(name, db, table string) UnbindValidatorOp {
	made := draft.Operation("ddl.UnbindValidatorOp", "UnbindValidator", "unbind_validator", "db", "repo", "table")
	return UnbindValidatorOp{operation: operation{boundTo(made.Named("unbind_validator", name, "a validator"), db, table)}}
}

// Repo takes the table of this name in another repository.
func (op UnbindValidatorOp) Repo(name string) UnbindValidatorOp {
	op.made = inRepo(op.made, name)
	return op
}

// ListValidatorsOf lists the validators that a table of a database is bound to.
func ListValidatorsOf(db, table string) ScopedOp {
	made := newScoped("ListValidatorsOf", "list_validators", "db", "repo").Named("list_validators", table, "a table")
	return ScopedOp{operation{made.Put("db", draft.Name(db, "a database"), "db")}}
}
