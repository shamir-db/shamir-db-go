package ddl

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// CreateIndexOp is the operation that CreateIndex makes. Its answer comes when the index is ready.
type CreateIndexOp struct {
	operation
	step
}

// CreateIndex makes an index of a table: Hash, Unique, Sorted, FullText, Functional or
// Vector. The name is one of the table, whatever the kind is.
//
// Only a Hash index is built while others write. The other kinds hold every write to the
// table back until they are done, which takes minutes for a large one, so they are made
// before the data comes. The server goes on building when the client no longer waits.
func CreateIndex(table, name string, kind IndexKind) CreateIndexOp {
	made := draft.Operation("ddl.CreateIndexOp", "CreateIndex",
		"create_index", "table", "fields", "unique", "sorted", "repo",
		"index_type", "fts_tokenizer", "fts_language", "functional_op",
		"vector_dim", "vector_metric", "vector_quantization", "include", "if_not_exists",
	)
	made = made.Named("create_index", name, "an index").Put("table", draft.Name(table, "a table"), "table").
		Set("unique", false).Set("sorted", false).Set("repo", mainRepo)
	var own indexKind
	if !form.IsNil(kind) {
		own = kind.index()
	}
	if own.call == "" {
		made = made.Note(form.Refuse("there is none: it is made by Hash, Unique, Sorted, FullText, Functional or Vector"), "kind")
	}
	made = made.Note(own.err)
	for _, member := range own.members {
		made = made.Set(member.Name, member.Value)
	}
	return CreateIndexOp{operation: operation{made}}
}

// Repo makes the index for the table of this name in another repository.
func (op CreateIndexOp) Repo(name string) CreateIndexOp {
	op.made = inRepo(op.made, name)
	return op
}

// IfNotExists makes it no error that the table has an index of this name already,
// whatever its kind is; the reply says which it was. In a migration it has no effect.
func (op CreateIndexOp) IfNotExists() CreateIndexOp {
	op.made = op.made.Set("if_not_exists", true)
	return op
}

// IndexKind says what an index can answer. It is made by Hash, Unique, Sorted, FullText,
// Functional or Vector.
type IndexKind interface{ index() indexKind }

// indexKind are the members that an index has by its kind.
type indexKind struct {
	// call is the call that makes the kind.
	call    string
	members value.Object
	err     error
}

// Format shows which kind it is.
func (k indexKind) Format(state fmt.State, _ rune) { form.Show(state, "ddl.IndexKind", k.call) }

func (k indexKind) index() indexKind { return k }

// with adds a member; step is the call that gives it.
func (k indexKind) with(name string, part form.Part, step string) indexKind {
	if k.err == nil {
		k.err = form.In(part.Err, step)
	}
	k.members = append(slices.Clip(k.members), value.Member{Name: name, Value: part.Tree})
	return k
}

// set adds a member of the kind itself.
func (k indexKind) set(name string, tree any) indexKind {
	return k.with(name, form.Part{Tree: tree}, "")
}

// on begins a kind of index on these fields.
func on(call string, fields ...query.FieldPath) indexKind {
	part := paths(fields)
	if len(fields) == 0 {
		part.Err = form.Refuse("an index has at least one field")
	}
	return indexKind{call: call}.with("fields", part, call)
}

// path is the field that an index or a rule works on, as an array of its names.
func path(field query.FieldPath) form.Part {
	part := field.Target()
	if _, isPath := part.Tree.([]any); part.Err == nil && !isPath {
		part.Err = form.Refuse("the record id is no field: it has neither an index nor a rule")
	}
	return part
}

func paths(fields []query.FieldPath) form.Part {
	list := make([]any, len(fields))
	for i, field := range fields {
		part := path(field)
		if part.Err != nil {
			return form.Part{Err: form.In(part.Err, form.Item("field", i))}
		}
		list[i] = part.Tree
	}
	return form.Part{Tree: list}
}

// HashIndex finds records by equal values.
type HashIndex struct{ indexKind }

// Hash finds the records with these values of all of its fields.
func Hash(fields ...query.FieldPath) HashIndex { return HashIndex{on("Hash", fields...)} }

// UniqueIndex is a HashIndex that refuses a second record with the same values.
type UniqueIndex struct{ indexKind }

// Unique finds the record with these values of all of its fields, and lets no other
// record have them.
func Unique(fields ...query.FieldPath) UniqueIndex {
	return UniqueIndex{on("Unique", fields...).set("unique", true)}
}

// SortedIndex finds records by the order of one field.
type SortedIndex struct{ indexKind }

// Sorted keeps the records in the order of a field: for Gt, Lt and Between, for OrderBy
// with Limit, and for Min and Max.
func Sorted(field query.FieldPath) SortedIndex {
	return SortedIndex{on("Sorted", field).set("sorted", true)}
}

// Include stores further fields in the index, so that a read of these alone needs no
// record.
func (i SortedIndex) Include(fields ...query.FieldPath) SortedIndex {
	const call = "Include"
	part := paths(fields)
	if len(fields) == 0 {
		part.Err = form.Refuse("no field is given")
	}
	for _, member := range i.members {
		if member.Name == "include" {
			part.Err = form.Refuse("it is given twice: name all fields in one call")
		}
	}
	i.indexKind = i.with("include", part, call)
	return i
}

// Tokenizer cuts a text into the words that a full-text index knows. Besides the constants
// there are Ngram and Stemmed.
type Tokenizer string

// The tokenizers without a parameter.
const (
	// Whitespace cuts at spaces.
	Whitespace Tokenizer = "whitespace"
	// Unicode cuts where the rules of Unicode end a word, and ignores case.
	Unicode Tokenizer = "unicode"
)

const (
	ngram   = "ngram"
	stemmed = "stemmed_"
)

// Ngram cuts a text into pieces of so many characters, 2 to 9, for parts of words and for
// languages that write without spaces.
func Ngram(characters int) Tokenizer { return Tokenizer(ngram + strconv.Itoa(characters)) }

// Stemmed cuts a text into words, leaves out those that say nothing, and takes the stem of
// the others: "running" is found by "run".
func Stemmed(language Language) Tokenizer { return Tokenizer(stemmed + string(language)) }

// Language is a language that Stemmed knows. The server also takes the English name of it,
// such as "german".
type Language string

// The languages of Stemmed.
const (
	Arabic     Language = "ar"
	Danish     Language = "da"
	Dutch      Language = "nl"
	English    Language = "en"
	Finnish    Language = "fi"
	French     Language = "fr"
	German     Language = "de"
	Greek      Language = "el"
	Hungarian  Language = "hu"
	Italian    Language = "it"
	Norwegian  Language = "no"
	Portuguese Language = "pt"
	Romanian   Language = "ro"
	Russian    Language = "ru"
	Spanish    Language = "es"
	Swedish    Language = "sv"
	Tamil      Language = "ta"
	Turkish    Language = "tr"
)

// languages are the names that the server knows for each of them.
var languages = []Language{
	Arabic, Danish, Dutch, English, Finnish, French, German, Greek, Hungarian, Italian, Norwegian, Portuguese,
	Romanian, Russian, Spanish, Swedish, Tamil, Turkish,
	"arabic", "danish", "dutch", "english", "finnish", "french", "german", "greek", "hungarian", "italian", "norwegian",
	"portuguese", "romanian", "russian", "spanish", "swedish", "tamil", "turkish",
}

func (t Tokenizer) part() form.Part {
	text := string(t)
	if language, isStemmed := strings.CutPrefix(text, stemmed); isStemmed {
		if !slices.Contains(languages, Language(language)) {
			return form.Part{Err: form.In(form.Refuse("%q is none of its languages", language), "Stemmed")}
		}
		return form.Part{Tree: text}
	}
	if digits, isNgram := strings.CutPrefix(text, ngram); isNgram {
		// Without a number the server takes 3.
		if digits != "" && (len(digits) != 1 || digits[0] < '2' || digits[0] > '9') {
			return form.Part{Err: form.In(form.Refuse("a piece has 2 to 9 characters, not %s", digits), "Ngram")}
		}
		return form.Part{Tree: text}
	}
	return draft.OneOf(t, Whitespace, Unicode)
}

// FullTextIndex finds records by the words of a text.
type FullTextIndex struct{ indexKind }

// FullText ranks the records whose text has the words of FTS. A search is cut into words
// by the same tokenizer.
func FullText(field query.FieldPath, tokenizer Tokenizer) FullTextIndex {
	const call = "FullText"
	return FullTextIndex{on(call, field).set("index_type", "fts").with("fts_tokenizer", tokenizer.part(), call)}
}

// FunctionalIndex finds records by a function of a field.
type FunctionalIndex struct{ indexKind }

// Functional finds records by a function of a field, for FieldPath.Computed: `lower`,
// `upper`, `trim` or `length`. The server indexes no other one.
func Functional(field query.FieldPath, function string) FunctionalIndex {
	const call = "Functional"
	return FunctionalIndex{on(call, field).set("index_type", "functional").
		with("functional_op", draft.OneOf(function, "lower", "upper", "trim", "length"), call)}
}

// Metric says how near two vectors are.
type Metric string

// The metrics.
const (
	// Cosine compares the directions.
	Cosine Metric = "cosine"
	// L2 is the distance.
	L2 Metric = "l2"
	// Dot is the product of the two.
	Dot Metric = "dot"
)

// Quantization stores vectors in less room.
type Quantization string

// SQ8 keeps one byte for each number: about a third of the memory, for a little of the
// precision.
const SQ8 Quantization = "sq8"

// VectorIndex finds records by near vectors.
type VectorIndex struct{ indexKind }

// Vector finds the records whose vectors are nearest to one, for VectorSimilarity. All
// vectors of the field have so many dimensions. A table has one such index at most.
func Vector(field query.FieldPath, dimensions uint32, metric Metric) VectorIndex {
	const call = "Vector"
	return VectorIndex{on(call, field).set("index_type", "vector").
		with("vector_dim", draft.Positive(uint64(dimensions), "the number of dimensions"), call).
		with("vector_metric", draft.OneOf(metric, Cosine, L2, Dot), call)}
}

// Quantized stores the vectors in less room.
func (i VectorIndex) Quantized(quantization Quantization) VectorIndex {
	i.indexKind = i.with("vector_quantization", draft.OneOf(quantization, SQ8), "Quantized")
	return i
}

// DropIndexOp is the operation that DropIndex makes. It needs Confirm.
type DropIndexOp struct{ operation }

// DropIndex removes an index of a table. It needs Confirm. What the index has answered
// goes on by reading the whole table; only VectorSimilarity and OnConflictSelect are
// refused without one.
func DropIndex(table, name string) DropIndexOp {
	made := draft.Operation("ddl.DropIndexOp", "DropIndex", "drop_index", "table", "repo", "hmac", "if_exists", "request_id")
	made = made.Named("drop_index", name, "an index").Put("table", draft.Name(table, "a table"), "table")
	return DropIndexOp{operation{made.Set("repo", mainRepo)}}
}

// Repo takes the table of this name in another repository.
func (op DropIndexOp) Repo(name string) DropIndexOp {
	op.made = inRepo(op.made, name)
	return op
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropIndexOp) IfExists() DropIndexOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// RequestID names this very operation by a new id, which value.NewRecordID makes. Then
// admin.DDLOpStatusRequest tells what has become of it when the reply was lost, and it runs
// once even when it is sent twice: with an id that the table has seen before nothing is
// done.
func (op DropIndexOp) RequestID(id value.RecordID) DropIndexOp {
	op.made = op.made.Put("request_id", draft.ID(id), "RequestID")
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropIndexOp) Confirm() DropIndexOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameIndexOp is the operation that RenameIndex makes.
type RenameIndexOp struct {
	operation
	step
}

// RenameIndex gives an index of a table another name.
func RenameIndex(table, from, to string) RenameIndexOp {
	made := draft.Operation("ddl.RenameIndexOp", "RenameIndex", "rename_index", "to", "table", "repo", "if_exists", "request_id")
	made = made.Named("rename_index", from, "an index").Put("to", draft.Name(to, "an index"), "to")
	return RenameIndexOp{operation: operation{made.Put("table", draft.Name(table, "a table"), "table")}}
}

// Repo takes the table of this name in another repository.
func (op RenameIndexOp) Repo(name string) RenameIndexOp {
	op.made = inRepo(op.made, name)
	return op
}

// IfExists makes it no error that there is none; the reply says which it was. In a migration
// it has no effect.
func (op RenameIndexOp) IfExists() RenameIndexOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// RequestID names this very operation, see DropIndexOp.RequestID. A migration takes none.
func (op RenameIndexOp) RequestID(id value.RecordID) RenameIndexOp {
	op.made = op.made.Put("request_id", draft.ID(id), "RequestID")
	return op
}
