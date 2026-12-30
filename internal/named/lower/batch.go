package lower

import (
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// mainRepo is the repository of a table that names none.
const mainRepo = "main"

// tableMembers hold the table of a data operation, the first of them counts.
var tableMembers = []string{"insert_into", "update", "delete_from", "from", "set"}

// inMain are the operations that work in `main` when they name no repository and whose
// dictionary has to be declared: they send field ids, or their reply has some.
var inMain = []string{
	"call", "create_index", "create_table", "set_table_schema", "add_schema_rule", "remove_schema_rule",
	"get_table_schema", "describe_table", "changes_since",
}

// repoOfTable is the first of [repository, table], else `main`.
func repoOfTable(table any) string {
	if pair, ok := tree.ItemsOf(table); ok && len(pair) > 0 {
		if repo, ok := pair[0].(string); ok {
			return repo
		}
	}
	return mainRepo
}

// repositoryOf is the repository that an operation names, by its table or its `repo`.
func repositoryOf(m tree.Members) (repo string, ok bool) {
	for _, name := range tableMembers {
		if table, ok := m.Get(name); ok {
			return repoOfTable(table), true
		}
	}
	named, _ := m.Get("repo")
	repo, ok = named.(string)
	return repo, ok
}

// repositoryOrMain is the repository that an operation works in.
func repositoryOrMain(node any) string {
	m, _ := tree.MembersOf(node)
	if repo, ok := repositoryOf(m); ok {
		return repo
	}
	return mainRepo
}

// get follows names into an object; where one is missing it gives nil.
func get(node any, names ...string) any {
	for _, name := range names {
		node, _ = tree.Get(node, name)
	}
	return node
}

// repositories collects names in the order they are met.
type repositories struct {
	order []string
	known map[string]struct{}
}

func (repos *repositories) add(repo string) {
	if _, known := repos.known[repo]; !known {
		repos.known[repo] = struct{}{}
		repos.order = append(repos.order, repo)
	}
}

// Repositories are those a request declares, in the order of its scope table. The
// request need not be right: what is wrong with it is said by the walk.
func Repositories(root any) []string {
	repos := repositories{known: map[string]struct{}{}}
	switch get(root, "op") {
	case "execute", "tx_execute":
		repos.collect(get(root, "batch", "queries"))
	case "create_cursor":
		repos.add(repositoryOrMain(get(root, "query")))
	case "get_record":
		if repo, ok := get(root, "repo").(string); ok {
			repos.add(repo)
		}
	}
	return repos.order
}

func (repos *repositories) collect(queries any) {
	operations, _ := tree.MembersOf(queries)
	for _, entry := range operations.All() {
		sources, _ := tree.ItemsOf(get(entry, "subscribe"))
		for _, source := range sources {
			if table, ok := tree.Get(source, "table"); ok {
				repos.add(repoOfTable(table))
			}
		}
		if call := get(entry, "deliver", "call"); isObject(call) {
			repos.add(repositoryOrMain(call))
		}
		m, _ := tree.MembersOf(entry)
		if repo, ok := repositoryOf(m); ok {
			repos.add(repo)
		} else if slices.ContainsFunc(inMain, m.Has) {
			repos.add(mainRepo)
		}
		body, nested := bodyOf(m)
		if !nested {
			body = get(entry, "deliver", "batch", "batch")
		}
		repos.collect(get(body, "queries"))
	}
}

func isObject(node any) bool {
	_, ok := tree.MembersOf(node)
	return ok
}

// bodyOf is the body inside of an operation.
func bodyOf(entry tree.Members) (body any, ok bool) {
	if body, ok = entry.Get("batch"); !ok {
		body, ok = entry.Get("for_each")
	}
	return body, ok
}

// ReadsOnly reports whether nothing in a request writes. Only then a name that nobody
// has written may stay unknown.
func ReadsOnly(root any) bool { return allRead(get(root, "batch", "queries")) }

func allRead(queries any) bool {
	operations, _ := tree.MembersOf(queries)
	for _, entry := range operations.All() {
		m, _ := tree.MembersOf(entry)
		body, nested := bodyOf(m)
		if nested && !allRead(get(body, "queries")) || !nested && !m.Has("from") && !m.Has("subscribe") {
			return false
		}
	}
	return true
}

// operation is one operation of a body, for those that refer to it.
type operation struct {
	slot  uint64
	entry any
}

// batch lowers a body. Its aliases are gathered first, because an operation may name a
// later one.
func (w *walk) batch(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	if label, given := m.Get("name"); given {
		// The label stays with the caller.
		if _, err := textOf(label, at.Key("name")); err != nil {
			return nil, err
		}
		m = m.Without("name")
	}
	in.body = map[string]operation{}
	if node, given := m.Get("queries"); given {
		at := at.Key("queries")
		queries, err := membersOf(node, at)
		if err != nil {
			return nil, err
		}
		if queries.Len() > maxEntries {
			return nil, at.Fail(tree.KindLimit, "a body holds at most %d operations", maxEntries)
		}
		for name, entry := range queries.All() {
			short, err := alias(name, at.Key(name))
			if err != nil {
				return nil, err
			}
			if _, twice := in.body[short]; twice {
				return nil, givenTwice(short, at.Key(name))
			}
			in.body[short] = operation{slot: uint64(len(in.body)), entry: entry}
		}
	}
	only, _ := m.Get("return_only")
	if aliases, _ := tree.ItemsOf(only); len(aliases) > maxEntries {
		return nil, at.Key("return_only").Fail(tree.KindLimit, "a body returns at most %d operations", maxEntries)
	}
	return w.members(members, m, at, in)
}

func givenTwice(name string, at *tree.Place) error {
	return at.Refuse("%s is given twice; a leading `@` is no part of the name", tree.Quote(name))
}

// requestID lowers the id of a batch; a text stays with the caller.
func (w *walk) requestID(node any, at *tree.Place, in scope) (any, error) {
	if _, ok := node.(string); ok {
		return uint64(0), nil
	}
	return w.value(w.batchID, node, at, in)
}

// queries lowers the operations of a body: a map of slots in their order.
func (w *walk) queries(node any, at *tree.Place, in scope) (any, error) {
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	entries := make(msgpack.Map, 0, m.Len())
	for name, entry := range m.All() {
		lowered, err := w.entry(entry, at.Key(name), in)
		if err != nil {
			return nil, err
		}
		entries = append(entries, msgpack.Entry{Key: uint64(len(entries)), Value: lowered})
	}
	return entries, nil
}

// entry lowers an operation and what may stand beside it: `after`, `when`.
func (w *walk) entry(node any, at *tree.Place, in scope) (any, error) {
	if in.bodies >= maxBodies {
		return nil, at.Fail(tree.KindLimit, "operations nest deeper than %d levels", maxBodies)
	}
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	members := w.queryEntry.Members.All()
	op := w.operationOf(m)
	in = in.inRepo(repositoryOf(op))
	entries := make(msgpack.Map, 0, len(members))
	for _, member := range members {
		if member.Number != w.num.entryOp {
			entries, err = w.member(entries, member, m, at, in)
		} else {
			var lowered any
			lowered, err = w.operation(op, at, in)
			entries = append(entries, msgpack.Entry{Key: member.Number, Value: lowered})
		}
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// operationOf are the members of an entry that belong to its operation.
func (w *walk) operationOf(entry tree.Members) tree.Members {
	for _, member := range w.queryEntry.Members.All() {
		if member.Number != w.num.entryOp {
			entry = entry.Without(member.Name)
		}
	}
	return entry
}

// aliasSlot lowers the name of another operation of the body.
func (w *walk) aliasSlot(node any, at *tree.Place, in scope) (any, error) {
	name, err := textOf(node, at)
	if err != nil {
		return nil, err
	}
	found, err := in.operation(name, at)
	if err != nil {
		return nil, err
	}
	return found.slot, nil
}

func (in scope) operation(name string, at *tree.Place) (operation, error) {
	found, ok := in.body[base(name)]
	if !ok {
		return found, at.Refuse("there is no operation %s here", tree.Quote(name))
	}
	return found, nil
}

// operation lowers what an entry does: one member names it.
func (w *walk) operation(m tree.Members, at *tree.Place, in scope) (any, error) {
	found, err := w.nameOfOperation(m, at)
	if err != nil {
		return nil, err
	}
	name := found.Name
	ref := found.Members.All()[0].Type
	var payload any
	if ref.Op != schema.OpNamed || ref.Type.Kind != schema.KindStruct && ref.Type.Kind != schema.KindEnum {
		if err := unknown(nil, m.Without(name), at); err != nil {
			return nil, err
		}
		node, _ := m.Get(name)
		payload, err = w.value(ref, node, at.Key(name), in)
	} else {
		if ref.Type.Members.Named(name) == nil && ref.Type.Form.Tag != name {
			// The member carries nothing, it only names the operation.
			if mark, _ := m.Get(name); mark != true {
				return nil, at.Key(name).Refuse("expected true")
			}
			m = m.Without(name)
		}
		payload, err = w.flat(ref.Type, m, at, in)
	}
	if err != nil {
		return nil, err
	}
	return one(found.Number, payload), nil
}

func (w *walk) nameOfOperation(m tree.Members, at *tree.Place) (*schema.Variant, error) {
	var found *schema.Variant
	first := ""
	for name := range m.All() {
		if first == "" {
			first = name
		}
		variant := w.operations.Variant(name)
		switch {
		case variant == nil || found != nil && found.Name == "update" && name == "set":
			// `set` holds the new values of an update.
		case found == nil || found.Name == "set" && name == "update":
			found = variant
		default:
			return nil, at.Refuse("the entry names two operations, %q and %q", found.Name, name)
		}
	}
	switch {
	case found != nil:
		return found, nil
	case first != "":
		return nil, at.Refuse("the entry names no operation; %s is not one", tree.Quote(first))
	}
	return nil, at.Refuse("the entry names no operation")
}

// tableRef lowers a table: its name in `main`, or [repository, table].
func (w *walk) tableRef(node any, at *tree.Place, _ scope) (any, error) {
	if name, ok := node.(string); ok {
		return name, nil
	}
	pair, ok := tree.ItemsOf(node)
	if !ok {
		return nil, at.Refuse("expected the name of a table or [repo, table], found %s", tree.KindOf(node))
	}
	if len(pair) == 2 {
		repo, isRepo := pair[0].(string)
		table, isTable := pair[1].(string)
		switch {
		case isRepo && isTable && repo == mainRepo:
			return table, nil
		case isRepo && isTable:
			return []any{repo, table}, nil
		}
	}
	return nil, at.Refuse("a table outside `main` is written [repo, table]")
}

// subBatch lowers a nested body and the values that it binds.
func (w *walk) subBatch(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	if err := unknown(members, m, at); err != nil {
		return nil, err
	}
	params := map[string]uint64{}
	var bound msgpack.Map
	if node, given := m.Get("bind"); given {
		at := at.Key("bind")
		bindings, err := membersOf(node, at)
		if err != nil {
			return nil, err
		}
		if bindings.Len() > maxEntries {
			return nil, at.Fail(tree.KindLimit, "a body takes at most %d bindings", maxEntries)
		}
		for name := range bindings.All() {
			param, err := alias(name, at.Key(name))
			if err != nil {
				return nil, err
			}
			if _, twice := params[param]; twice {
				return nil, givenTwice(param, at.Key(name))
			}
			params[param] = uint64(len(params))
		}
		for name, node := range bindings.All() {
			lowered, err := w.filterValue(node, at.Key(name), in)
			if err != nil {
				return nil, err
			}
			bound = append(bound, msgpack.Entry{Key: uint64(len(bound)), Value: lowered})
		}
	}
	body, err := w.nested(m, "batch", params, at, in)
	if err != nil {
		return nil, err
	}
	entries := one(w.num.subBatch, body)
	if len(bound) > 0 {
		entries = append(entries, msgpack.Entry{Key: w.num.subBatchBind, Value: bound})
	}
	return entries, nil
}

// forEach lowers a body that runs once for each item of `over`.
func (w *walk) forEach(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	if err := unknown(members, m, at); err != nil {
		return nil, err
	}
	node, err := needed(m, "over", at)
	if err != nil {
		return nil, err
	}
	over, err := w.filterValue(node, at.Key("over"), in)
	if err != nil {
		return nil, err
	}
	if node, err = needed(m, "bind_row", at); err != nil {
		return nil, err
	}
	name, err := textOf(node, at.Key("bind_row"))
	if err != nil {
		return nil, err
	}
	if name, err = alias(name, at.Key("bind_row")); err != nil {
		return nil, err
	}
	const row = uint64(0)
	body, err := w.nested(m, "for_each", map[string]uint64{name: row}, at, in)
	if err != nil {
		return nil, err
	}
	return msgpack.Map{
		{Key: w.num.forEachOver, Value: over},
		{Key: w.num.forEachRow, Value: row},
		{Key: w.num.forEach, Value: body},
	}, nil
}

func needed(m tree.Members, name string, at *tree.Place) (any, error) {
	node, given := m.Get(name)
	if !given {
		return nil, at.Key(name).Refuse("the member is missing")
	}
	return node, nil
}

// nested lowers a body inside of an operation. It sees its own operations and bindings
// and none of those around it.
func (w *walk) nested(m tree.Members, name string, params map[string]uint64, at *tree.Place, in scope) (any, error) {
	node, err := needed(m, name, at)
	if err != nil {
		return nil, err
	}
	at = at.Key(name)
	body, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	in.params = params
	in.bodies++
	return w.batch(w.body.Members.All(), body, at, in)
}

// subscribe: the names of a subscription have to exist when it is made.
func (w *walk) subscribe(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	in.use, in.subscribed = Write, true
	return w.members(members, m, at, in)
}

func (w *walk) source(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	if table, given := m.Get("table"); given {
		in.repo = repoOfTable(table)
	}
	return w.members(members, m, at, in)
}

func (w *walk) call(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	repo, _ := m.Get("repo")
	name, ok := repo.(string)
	if !ok {
		name = mainRepo
	}
	in.repo = name
	return w.members(members, m, at, in)
}

// Operation is what a request has numbered in one of its operations: whoever reads the
// reply gives the numbers their names back.
type Operation struct {
	// Alias is the name of the operation in its body; the read of a cursor has none.
	Alias string
	// Name is what the operation does: `from`, `insert_into`, `batch`.
	Name string
	// Repo is the repository of its field names; a subscription has Sources instead.
	Repo string
	// Sources are the repositories of the sources of a subscription, by their place in
	// it: a pushed record names its source by this ordinal.
	Sources []string
	// Columns are the labels of its output columns, by their slots. A query of whole
	// records and every other operation has none.
	Columns []string
	// History: it reads the versions of whole records, see HistoryNames.
	History bool
	// Operations are those of the body inside, by their slots.
	Operations []Operation
	// Transactional: the body inside runs as one transaction.
	Transactional bool
	// Detail tells operations of one name apart: what a `list` lists, which step of a
	// migration an `application_schema` is.
	Detail string
	// Subject is the table or the repository that the operation is about, where its reply
	// may leave that to the request.
	Subject string
	// Registers are the names of an `interner_touch`: its reply has only their ids.
	Registers []string
}

// aboutTheirName are the operations whose Subject is the text of the member that names them.
var aboutTheirName = []string{
	"describe_table", "get_table_schema", "set_table_schema", "add_schema_rule", "remove_schema_rule",
	"get_buffer_config", "set_buffer_config", "alter_buffer_config", "interner_dump", "interner_touch",
}

// Operations describes a request that Request has accepted.
func Operations(root any) ([]Operation, error) {
	plan, err := load()
	if err != nil {
		return nil, internal(err)
	}
	w := &walk{plan: plan}
	switch get(root, "op") {
	case "create_cursor":
		return []Operation{w.describe("", get(root, "query"))}, nil
	case "get_record":
		// It reads one whole record.
		repo, _ := get(root, "repo").(string)
		return []Operation{{Name: "from", Repo: repo}}, nil
	}
	return w.describeBody(get(root, "batch")), nil
}

func (w *walk) describeBody(body any) []Operation {
	var operations []Operation
	queries, _ := tree.MembersOf(get(body, "queries"))
	for name, entry := range queries.All() {
		operations = append(operations, w.describe(base(name), entry))
	}
	return operations
}

func (w *walk) describe(alias string, entry any) Operation {
	m, _ := tree.MembersOf(entry)
	o := Operation{Alias: alias}
	if sources, ok := tree.ItemsOf(get(entry, "subscribe")); ok {
		for _, source := range sources {
			o.Sources = append(o.Sources, repoOfTable(get(source, "table")))
		}
	} else {
		o.Repo = repositoryOrMain(entry)
	}
	if found, err := w.nameOfOperation(w.operationOf(m), nil); err == nil {
		o.Name = found.Name
	}
	if m.Has("from") {
		if read, err := columnsOf(m, nil); err == nil && !read.all {
			o.Columns = read.names
		} else if err == nil {
			o.History = isHistory(m)
		}
	}
	body, nested := bodyOf(m)
	if !nested {
		// A subscription may run a body for each event.
		body = get(entry, "deliver", "batch", "batch")
	}
	o.Operations = w.describeBody(body)
	o.Transactional = get(body, "transactional") == true
	o.explain(entry)
	return o
}

// explain keeps what the reply to an administrative operation leaves to the request.
func (o *Operation) explain(entry any) {
	switch o.Name {
	case "list":
		o.Detail, _ = get(entry, "list").(string)
		o.Subject, _ = get(entry, "table").(string)
	case "application_schema":
		o.Detail, _ = get(entry, "operation").(string)
	case "interner_touch":
		names, _ := tree.ItemsOf(get(entry, "names"))
		for _, name := range names {
			text, _ := tree.TextOf(name)
			o.Registers = append(o.Registers, text)
		}
	}
	if slices.Contains(aboutTheirName, o.Name) {
		o.Subject, _ = get(entry, o.Name).(string)
	}
}
