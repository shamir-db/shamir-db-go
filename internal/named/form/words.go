package form

import (
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// calls are the methods of a field that make a filter, by their operators.
var calls = map[string]string{
	"eq": "Eq", "ne": "Ne", "gt": "Gt", "gte": "Gte", "lt": "Lt", "lte": "Lte", "in": "In", "not_in": "NotIn",
	"like": "Like", "i_like": "ILike", "regex": "Regex", "is_null": "IsNull", "is_not_null": "IsNotNull",
	"exists": "Exists", "not_exists": "NotExists", "contains": "Contains", "contains_any": "ContainsAny",
	"contains_all": "ContainsAll", "between": "Between", "fts": "FTS", "vector_similarity": "VectorSimilarity",
	"computed": "Computed",
}

// CallOf is the method that makes a filter of this operator.
func CallOf(op string) string {
	if call, known := calls[op]; known {
		return call
	}
	return op
}

// members are the calls or parameters behind members that hold nothing further.
var members = map[string]string{
	"id": "ID", "name": "Name", "isolation": "Isolation", "durability": "Durability",
	"index_visibility": "IndexVisibility", "visibility_wait": "WaitVisibleFor", "return_only": "ReturnOnly",
	"limits": "Limits", "after": "DependsOn", "from": "From", "insert_into": "Insert", "update": "Update",
	"delete_from": "Delete", "repo": "Repo", "bind_row": "row", "order_by": "OrderBy", "on_conflict": "OnConflictSelect",
	"events": "On",
}

// Vocabulary are the words of one operation of a batch, or of one whole request that is no
// batch. The operations of package query have theirs in this file.
type Vocabulary struct {
	// Call is said first: `CreateIndex`. With Named the value of the first member, which
	// is the name of the operation in the request, stands behind it: `CreateIndex "age"`.
	// It is empty when the builder says nothing.
	Call  string
	Named bool
	// Members are the words for the other members. One without a word is left as it is.
	Members map[string]Word
}

// Word is what a builder says for a member: a call or a parameter. It is empty when the
// builder says nothing of its own there.
type Word struct {
	Step string
	// Item names an item of a member that is a list: `rule 0`.
	Item string
	// Members are the words inside of an object. Without them Inside says how a place
	// goes on behind the word.
	Members map[string]Word
	Inside  Inside
}

// Inside says what a member holds.
type Inside uint8

const (
	// InsideNothing: nothing further is said.
	InsideNothing Inside = iota
	// InsideNames: the members are left as the request has them, `rule.path[0]`.
	InsideNames
	// InsideRecord is data, and expressions in it: `"address": item 0`.
	InsideRecord
	// InsideValue is a value or an expression: `Fn "f": argument 0`.
	InsideValue
	// InsideFilter is a filter: `field "age": Gte`.
	InsideFilter
	// InsideOperation is an operation with words of its own.
	InsideOperation
)

// vocabularies are registered while the program starts and only read afterwards.
var vocabularies = map[string]Vocabulary{}

// Speak gives the words of an operation or a request, by the name that the wire has for
// it. A package calls it in its init for each of its own. The member that names an
// operation has to be the first one of the part.
func Speak(op string, words Vocabulary) { vocabularies[op] = words }

// step is one step of a path of the named form: a name, or an index when it is not -1.
type step struct {
	name  string
	index int
}

// stepsOf reads the path of a refusal: `$.batch.queries["two words"].values[0]`.
func stepsOf(path string) []step {
	var steps []step
	path = strings.TrimPrefix(path, "$")
	for path != "" {
		if quoted, isQuoted := strings.CutPrefix(path, "["); isQuoted {
			if text, err := strconv.QuotedPrefix(quoted); err == nil {
				name, _ := strconv.Unquote(text)
				steps = append(steps, step{name: name, index: -1})
				path = strings.TrimPrefix(quoted[len(text):], "]")
				continue
			}
			digits, rest, _ := strings.Cut(quoted, "]")
			index, _ := strconv.Atoi(digits)
			steps = append(steps, step{index: index})
			path = rest
			continue
		}
		path = strings.TrimPrefix(path, ".")
		end := strings.IndexAny(path, ".[")
		if end < 0 {
			end = len(path)
		}
		if strings.HasPrefix(path[end:], "...") {
			// A long name was cut.
			end += len("...")
		}
		steps = append(steps, step{name: path[:end], index: -1})
		path = path[end:]
	}
	return steps
}

// speaker follows a path through the tree of a request and says each step as a builder
// would. What it has no word for is left as it is.
type speaker struct {
	path  []step
	words []string
}

// words are the steps of a mistake for the place of a refusal.
func words(request any, path string) []string {
	s := speaker{path: stepsOf(path)}
	op, _ := memberOf(request, "op").(string)
	if own, known := vocabularies[op]; known {
		s.own(own, "", request)
		return append(s.words, s.rest()...)
	}
	switch name, inner := s.member(request); name {
	case "":
	case "batch":
		s.body(inner)
	case "query":
		s.say("query")
		s.entry(inner)
	default:
		s.say(name)
	}
	return append(s.words, s.rest()...)
}

func (s *speaker) say(words ...string) {
	for _, word := range words {
		if word != "" {
			s.words = append(s.words, word)
		}
	}
}

// rest is what was not followed.
func (s *speaker) rest() []string {
	var text strings.Builder
	for _, step := range s.path {
		if step.index >= 0 {
			text.WriteString("[" + strconv.Itoa(step.index) + "]")
			continue
		}
		if text.Len() > 0 {
			text.WriteByte('.')
		}
		text.WriteString(step.name)
	}
	if text.Len() == 0 {
		return nil
	}
	return []string{text.String()}
}

// stop leaves out the rest: the words already say enough.
func (s *speaker) stop() { s.path = nil }

// member follows a name into an object. It gives the whole name, which a path may cut.
func (s *speaker) member(node any) (name string, inner any) {
	if len(s.path) == 0 || s.path[0].index >= 0 {
		return "", nil
	}
	name = s.path[0].name
	cut, isCut := strings.CutSuffix(name, "...")
	object, _ := node.(value.Object)
	for _, member := range object {
		if member.Name == name || isCut && strings.HasPrefix(member.Name, cut) {
			s.path = s.path[1:]
			return member.Name, member.Value
		}
	}
	return "", nil
}

// item follows an index into a list.
func (s *speaker) item(node any) (index int, inner any, ok bool) {
	items, _ := node.([]any)
	if len(s.path) == 0 || s.path[0].index < 0 || s.path[0].index >= len(items) {
		return 0, nil, false
	}
	index = s.path[0].index
	s.path = s.path[1:]
	return index, items[index], true
}

func (s *speaker) body(node any) {
	name, inner := s.member(node)
	switch name {
	case "":
	case "queries":
		if alias, entry := s.member(inner); alias != "" {
			s.say(Quote("operation", alias))
			s.entry(entry)
		}
	default:
		s.word(name)
	}
}

// word says a member that a call or a parameter of its own stands for.
func (s *speaker) word(name string) {
	word, known := members[name]
	if !known {
		s.unsaid(name)
		return
	}
	s.say(word)
	s.stop()
}

// unsaid puts a member back for which there is no word.
func (s *speaker) unsaid(name string) {
	s.path = append([]step{{name: name, index: -1}}, s.path...)
}

// at reports whether the path goes on with this member.
func (s *speaker) at(name string) bool {
	return len(s.path) > 0 && s.path[0].index < 0 && s.path[0].name == name
}

// own follows a path by the words that a package has given; first is the name that the
// call has behind it.
func (s *speaker) own(own Vocabulary, first string, node any) {
	switch {
	case own.Call != "" && own.Named:
		s.say(Quote(own.Call, first))
	default:
		s.say(own.Call)
	}
	s.ownMember(own.Members, node)
}

func (s *speaker) ownMember(words map[string]Word, node any) {
	name, inner := s.member(node)
	if name == "" && len(s.path) > 0 && s.path[0].index < 0 {
		// The member is missing, and that is the mistake.
		name, s.path = s.path[0].name, s.path[1:]
	}
	word, known := words[name]
	switch {
	case name == "":
		return
	case !known:
		s.unsaid(name)
		return
	}
	s.say(word.Step)
	if word.Item != "" {
		if index, item, ok := s.item(inner); ok {
			s.say(Item(word.Item, index))
			inner = item
		}
	}
	if word.Members != nil {
		s.ownMember(word.Members, inner)
		return
	}
	switch word.Inside {
	case InsideNothing:
		s.stop()
	case InsideRecord:
		s.data(inner)
	case InsideValue:
		s.value(inner)
	case InsideFilter:
		s.filter(inner)
	case InsideOperation:
		s.entry(inner)
	}
}

func (s *speaker) entry(node any) {
	object, _ := node.(value.Object)
	op := ""
	if len(object) > 0 {
		op = object[0].Name
	}
	if own, known := vocabularies[op]; known && !s.at("when") && !s.at("after") {
		first, _ := object[0].Value.(string)
		s.own(own, first, node)
		return
	}
	if op == "call" {
		name, _ := object[0].Value.(string)
		s.say(Quote("Call", name))
	}
	name, inner := s.member(node)
	switch name {
	case "":
	case "where":
		if op == "from" {
			s.say("Where")
		} else {
			s.say("where")
		}
		s.filter(inner)
	case "when":
		s.say("When")
		s.filter(inner)
	case "select":
		s.selection(op, inner)
	case "group_by":
		if clause, having := s.member(inner); clause == "having" {
			s.say("Having")
			s.filter(having)
			return
		}
		s.say("GroupBy")
		s.stop()
	case "pagination":
		if clause, key := s.member(inner); clause == "key" {
			s.say("After")
			s.data(key)
			return
		}
		s.say("Page")
	case "temporal":
		s.say("AsOf")
	case "values":
		if index, record, ok := s.item(inner); ok {
			s.say(Item("record", index))
			s.data(record)
		}
	case "set":
		if op == name {
			s.say("Upsert")
			s.stop()
			return
		}
		s.say("changes")
		s.data(inner)
	case "key":
		s.say("key")
		s.data(inner)
	case "value":
		s.say("record")
		s.data(inner)
	case "params":
		s.argument(inner)
	case "batch", "for_each":
		s.body(inner)
	case "bind":
		if name, bound := s.member(inner); name != "" {
			s.say(Quote("Bind", name))
			s.value(bound)
		}
	case "over":
		s.say("list")
		s.value(inner)
	case "subscribe":
		if _, source, ok := s.item(inner); ok {
			s.source(source)
		}
	case "deliver":
		switch kind, inner := s.member(inner); kind {
		case "call":
			s.say("DeliverCall")
			s.entry(inner)
		case "batch":
			s.say("DeliverBatch")
			s.entry(inner)
		}
	default:
		s.word(name)
	}
}

func (s *speaker) source(node any) {
	name, inner := s.member(node)
	object, _ := node.(value.Object)
	for _, member := range object {
		if table, isText := nameOf(member.Value); isText && member.Name == "table" {
			s.say(Quote("Watch", table))
		}
	}
	switch name {
	case "":
	case "filter":
		s.say("Where")
		s.filter(inner)
	case "table":
		s.stop()
	default:
		s.word(name)
	}
}

// nameOf is the name of a table without its repository.
func nameOf(node any) (name string, ok bool) {
	if pair, isPair := node.([]any); isPair && len(pair) == 2 {
		node = pair[1]
	}
	name, ok = node.(string)
	return name, ok
}

func (s *speaker) selection(op string, node any) {
	if op != "from" {
		s.say("Returning")
		s.stop()
		return
	}
	s.say("Select")
	if name, items := s.member(node); name == "items" {
		if index, column, ok := s.item(items); ok {
			s.say(Item("column", index))
			s.column(column)
		}
	}
}

func (s *speaker) column(node any) {
	name, inner := s.member(node)
	switch name {
	case "":
	case "input":
		s.value(inner)
	case "args":
		function, _ := memberOf(node, "name").(string)
		what := "Fn"
		if memberOf(node, "type") == any("aggregate_fn") {
			what = "AggregateFn"
		}
		s.say(Quote(what, function))
		s.argument(inner)
	default:
		s.stop()
	}
}

func memberOf(node any, name string) any {
	inner, _ := tree.Get(node, name)
	return inner
}

func (s *speaker) argument(node any) {
	if index, argument, ok := s.item(node); ok {
		s.say(Item("argument", index))
		s.value(argument)
	}
}

func (s *speaker) filter(node any) {
	op, _ := memberOf(node, "op").(string)
	field := memberOf(node, "field")
	name, inner := s.member(node)
	switch {
	case field != nil:
		s.say(FieldStep(field), CallOf(op))
	case op == "value_compare":
		cmp, _ := memberOf(node, "cmp").(string)
		s.say(CallOf(cmp))
	}
	switch name {
	case "":
	case "filters":
		if _, filter, ok := s.item(inner); ok {
			s.filter(filter)
		}
	case "filter":
		s.filter(inner)
	case "value":
		s.value(inner)
	case "values":
		if index, compared, ok := s.item(inner); ok {
			s.say(Item("value", index))
			s.value(compared)
		}
	case "expr_args":
		s.argument(inner)
	case "from", "to", "left", "right":
		s.say(name)
		s.value(inner)
	case "field":
		s.stop()
	default:
		s.say(name)
	}
}

// value follows a path into an operand: a literal, a list or an expression.
func (s *speaker) value(node any) {
	if index, item, ok := s.item(node); ok {
		s.say(Item("item", index))
		s.value(item)
		return
	}
	name, inner := s.member(node)
	text, _ := inner.(string)
	switch name {
	case "":
	case "$fn":
		function, _ := memberOf(inner, "name").(string)
		s.say(Quote("Fn", text+function))
		if part, args := s.member(inner); part == "args" {
			s.argument(args)
		}
	case "$expr":
		op, _ := memberOf(inner, "op").(string)
		s.say(Quote("Apply", op))
		if part, args := s.member(inner); part == "args" {
			s.argument(args)
		}
	case "$cond":
		s.say("Cond")
		switch part, branch := s.member(inner); part {
		case "if":
			s.say("condition")
			s.filter(branch)
		case "then":
			s.say("then")
			s.value(branch)
		case "else":
			s.say("otherwise")
			s.value(branch)
		}
	case "$query", "path":
		alias, _ := memberOf(node, "$query").(string)
		s.say(Quote("Result", alias))
		s.stop()
	case "$param":
		s.say(Quote("Param", text))
	case "$event":
		s.say(Quote("Event", text))
	case "$ref":
		s.say(FieldStep(inner))
		s.stop()
	default:
		s.say(tree.Quote(name))
	}
}

// data follows a path into a record.
func (s *speaker) data(node any) {
	if index, item, ok := s.item(node); ok {
		s.say(Item("item", index))
		s.data(item)
		return
	}
	object, _ := node.(value.Object)
	if len(object) > 0 && len(s.path) > 0 && isExpression(object) {
		s.value(node)
		return
	}
	name, inner := s.member(node)
	switch name {
	case "":
	case "$map":
		// Its names are data, also one that would make an expression elsewhere.
		if name, inner = s.member(inner); name != "" {
			s.say(tree.Quote(name))
			s.data(inner)
		}
	default:
		s.say(tree.Quote(name))
		s.data(inner)
	}
}

// isExpression: data that looks like an expression is always marked as a map.
func isExpression(object value.Object) bool {
	switch object[0].Name {
	case "$fn", "$expr", "$cond", "$param", "$event", "$ref":
		return len(object) == 1
	case "$query":
		return true
	}
	return false
}

// FieldStep names a field in a mistake, from the tree of its path.
func FieldStep(node any) string {
	names, isPath := node.([]any)
	if !isPath {
		return "record id"
	}
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		text, _ := name.(string)
		quoted = append(quoted, tree.Quote(text))
	}
	return strings.TrimSpace("field " + strings.Join(quoted, "."))
}
