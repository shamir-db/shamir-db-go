package adminwire

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func compare(input any, nested func(string, any) error) error {
	return object(input, "CompareDto", 1, []uint64{0, 1}, func(id uint64, v any) error {
		if id == 0 {
			return idPath(v, nested, false)
		}
		return stringValue(v, "comparison operator")
	})
}

func foreignKey(input any, nested func(string, any) error) error {
	return object(input, "ForeignKeyDto", 3, []uint64{0, 1}, func(id uint64, v any) error {
		switch id {
		case 0:
			return stringValue(v, "ref_table")
		case 1:
			return idPath(v, nested, true)
		case 2, 3:
			return enumNumber("FkAction", v, 3)
		}
		return nil
	})
}

func constraints(input any, nested func(string, any) error) error {
	return object(input, "ConstraintsDto", 17, nil, func(id uint64, v any) error {
		if id <= 14 && v == nil {
			return nil
		}
		switch id {
		case 0, 1, 2:
			return optional(v, func(x any) error { return boolValue(x, "boolean constraint") })
		case 3, 4:
			return optional(v, numDto)
		case 5, 6, 7:
			return optional(v, func(x any) error { _, err := asUint(x, "length constraint"); return err })
		case 8:
			return optional(v, func(x any) error {
				items, err := arrayValue(x, "one_of")
				if err != nil {
					return err
				}
				for i, item := range items {
					if err := literalDVal(item, nested, 0); err != nil {
						return fmt.Errorf("one_of[%d]: %w", i, err)
					}
				}
				return nil
			})
		case 9:
			return optional(v, func(x any) error { return external(nested, "FilterValue", x) })
		case 10, 11, 12:
			return optional(v, func(x any) error { return stringValue(x, "string constraint") })
		case 13:
			return optional(v, func(x any) error { return compare(x, nested) })
		case 14:
			return optional(v, func(x any) error { return foreignKey(x, nested) })
		case 15:
			return optional(v, func(x any) error { return boolValue(x, "unique") })
		case 16, 17:
			return boolValue(v, "timestamp constraint")
		}
		return nil
	})
}

func fieldRule(input any, nested func(string, any) error) error {
	return object(input, "FieldRuleDto", 20, []uint64{0, 1}, func(id uint64, v any) error {
		switch id {
		case 0:
			return idPath(v, nested, false)
		case 1:
			return stringValue(v, "type")
		case 2:
			return boolValue(v, "keyset_safe")
		case 3, 4, 5:
			return optional(v, func(x any) error { return boolValue(x, "boolean constraint") })
		case 6, 7:
			return optional(v, numDto)
		case 8, 9, 10:
			return optional(v, func(x any) error { _, err := asUint(x, "length constraint"); return err })
		case 11:
			return optional(v, func(x any) error {
				items, err := arrayValue(x, "one_of")
				if err != nil {
					return err
				}
				for i, item := range items {
					if err := literalDVal(item, nested, 0); err != nil {
						return fmt.Errorf("one_of[%d]: %w", i, err)
					}
				}
				return nil
			})
		case 12:
			return optional(v, func(x any) error { return external(nested, "FilterValue", x) })
		case 13, 14, 15:
			return optional(v, func(x any) error { return stringValue(x, "string constraint") })
		case 16:
			return optional(v, func(x any) error { return compare(x, nested) })
		case 17:
			return optional(v, func(x any) error { return foreignKey(x, nested) })
		case 18:
			return optional(v, func(x any) error { return boolValue(x, "unique") })
		case 19, 20:
			return boolValue(v, "timestamp constraint")
		}
		return nil
	})
}

// literalDVal rejects executable and reflective extensions recursively, then
// delegates the actual DVal grammar to the caller.
func literalDVal(input any, nested func(string, any) error, depth int) error {
	if err := rejectExtensions(input, depth); err != nil {
		return err
	}
	return external(nested, "DVal", input)
}

func rejectExtensions(input any, depth int) error {
	if depth > 64 {
		return fmt.Errorf("DVal nesting exceeds 64")
	}
	switch v := input.(type) {
	case msgpack.Ext:
		return fmt.Errorf("executable and reflective DVal extensions are not allowed")
	case []any:
		for i, item := range v {
			if err := rejectExtensions(item, depth+1); err != nil {
				return fmt.Errorf("array item %d: %w", i, err)
			}
		}
	case msgpack.Map:
		for i, entry := range v {
			if err := rejectExtensions(entry.Key, depth+1); err != nil {
				return fmt.Errorf("map key %d: %w", i, err)
			}
			if err := rejectExtensions(entry.Value, depth+1); err != nil {
				return fmt.Errorf("map value %d: %w", i, err)
			}
		}
	}
	return nil
}

func createIndex(input any, nested func(string, any) error) error {
	return object(input, "CreateIndexOp", 15, []uint64{0, 1, 2}, func(id uint64, v any) error {
		switch id {
		case 0, 1:
			return stringValue(v, "index name/table")
		case 2, 14:
			paths, err := arrayValue(v, "index paths")
			if err != nil {
				return err
			}
			for i, path := range paths {
				if err := idPath(path, nested, false); err != nil {
					return fmt.Errorf("path %d: %w", i, err)
				}
			}
			return nil
		case 3, 4, 15:
			return boolValue(v, "index flag")
		case 5:
			return stringValue(v, "repo")
		case 6:
			return optional(v, func(x any) error { return stringValue(x, "index_type") })
		case 8, 9:
			return optional(v, func(x any) error { return stringValue(x, "index option") })
		case 7:
			return optional(v, validTokenizer)
		case 10:
			if v == nil {
				return fmt.Errorf("functional_args cannot be explicit null")
			}
			items, err := arrayValue(v, "functional_args")
			if err != nil {
				return err
			}
			for i, item := range items {
				if err := literalDVal(item, nested, 0); err != nil {
					return fmt.Errorf("functional_args[%d]: %w", i, err)
				}
			}
			return nil
		case 11:
			return optional(v, func(x any) error { return uint32Value(x, "vector_dim") })
		case 12:
			return optional(v, func(x any) error { return validStringOneOf(x, "vector_metric", "l2", "dot", "cosine") })
		case 13:
			if v == nil {
				return nil
			}
			if err := stringValue(v, "vector_quantization"); err != nil {
				return err
			}
			if !equalFoldASCII(v.(string), "sq8") {
				return fmt.Errorf("vector_quantization must be sq8")
			}
			return nil
		}
		return nil
	})
}

func validTokenizer(input any) error {
	if err := stringValue(input, "fts_tokenizer"); err != nil {
		return err
	}
	v := input.(string)
	if v == "whitespace" || v == "unicode" || v == "ngram" {
		return nil
	}
	if strings.HasPrefix(v, "ngram") {
		suffix := strings.TrimPrefix(v, "ngram")
		if suffix != "" {
			n, err := parseSmallDecimal(suffix)
			if err == nil && n > 0 {
				return nil
			}
		}
	}
	if strings.HasPrefix(v, "stemmed_") {
		lang := strings.TrimPrefix(v, "stemmed_")
		for _, x := range []string{"english", "en", "russian", "ru", "arabic", "ar", "danish", "da", "dutch", "nl", "finnish", "fi", "french", "fr", "german", "de", "greek", "el", "hungarian", "hu", "italian", "it", "norwegian", "no", "portuguese", "pt", "romanian", "ro", "spanish", "es", "swedish", "sv", "tamil", "ta", "turkish", "tr"} {
			if lang == x {
				return nil
			}
		}
	}
	return fmt.Errorf("unknown fts_tokenizer %q", v)
}
func parseSmallDecimal(s string) (uint64, error) {
	var n uint64
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not decimal")
		}
		n = n*10 + uint64(r-'0')
		if n > 255 {
			return 0, fmt.Errorf("too large")
		}
	}
	return n, nil
}
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func durability(input any) error {
	return object(input, "DurabilityOverride", 5, nil, func(id uint64, v any) error {
		if v == nil {
			return nil
		}
		switch id {
		case 0:
			return enumNumber("WalCommitTier", v, 1)
		case 1, 4, 5:
			if text, ok := v.(string); ok {
				value, err := strconv.ParseUint(text, 10, 64)
				if err != nil {
					return fmt.Errorf("retention string must be a u64 decimal")
				}
				if value == 0 {
					return fmt.Errorf("retention value must be nonzero")
				}
				return nil
			}
			n, err := asUint(v, "retention value")
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("retention value must be nonzero")
			}
			return nil
		case 2:
			return enumNumber("RetentionOverflow", v, 1)
		case 3:
			return enumNumber("ReplicationServe", v, 1)
		}
		return nil
	})
}

func internerDelta(input any) error {
	return object(input, "InternerDelta", 1, []uint64{0, 1}, func(id uint64, v any) error {
		if id == 0 {
			_, err := asUint(v, "epoch")
			return err
		}
		items, err := arrayValue(v, "entries")
		if err != nil {
			return err
		}
		for i, item := range items {
			if err := tuple2(item, func(x any) error { _, err := asUint(x, "entry id"); return err }, func(x any) error { return stringValue(x, "entry name") }, "entry"); err != nil {
				return fmt.Errorf("entries[%d]: %w", i, err)
			}
		}
		return nil
	})
}

func transactionInfo(input any, nested func(string, any) error) error {
	present := make(map[uint64]any)
	err := object(input, "TransactionInfo", 8, []uint64{0, 1}, func(id uint64, v any) error {
		present[id] = v
		switch id {
		case 0:
			_, err := asUint(v, "transaction id")
			return err
		case 1:
			return enumNumber("TransactionStatus", v, 2)
		case 2, 4:
			return optional(v, func(x any) error { return external(nested, "WireFault", x) })
		case 3, 5, 6:
			return optional(v, func(x any) error { _, err := asUint(x, "transaction integer"); return err })
		case 7:
			return boolValue(v, "materialized")
		case 8:
			return optional(v, func(x any) error { return external(nested, "VisibilityState", x) })
		}
		return nil
	})
	if err != nil {
		return err
	}
	status, _ := present[1].(uint64)
	visibility := present[8]
	reason := present[2]
	commitVersion, hasCommit := present[6]
	switch status {
	case 0:
		if visibility == nil {
			return fmt.Errorf("committed transaction requires visibility")
		}
		if reason != nil {
			return fmt.Errorf("committed transaction forbids reason")
		}
	case 1:
		if visibility != nil {
			return fmt.Errorf("aborted transaction forbids visibility")
		}
	case 2:
		if visibility != nil || reason != nil || !hasCommit || commitVersion == nil {
			return fmt.Errorf("indeterminate transaction requires commit_version and forbids visibility/reason")
		}
	}
	return nil
}

func seedStatus(input any, nested func(string, any) error) error { return seedMap(input, 0, nested) }
func seedMap(input any, table int, nested func(string, any) error) error {
	m, ok := input.(msgpack.Map)
	if !ok {
		return fmt.Errorf("catalogue projection must be a numeric map")
	}
	seen := make(map[uint64]bool, len(m))
	limits := []uint64{13, 6, 1, 1}
	if table < 0 || table >= len(limits) {
		return fmt.Errorf("invalid catalogue table")
	}
	for _, entry := range m {
		id, ok := entry.Key.(uint64)
		if !ok {
			return fmt.Errorf("catalogue member id must be unsigned")
		}
		if seen[id] {
			return fmt.Errorf("duplicate catalogue member %d", id)
		}
		seen[id] = true
		if id > limits[table] {
			return fmt.Errorf("unmodelled catalogue member %d", id)
		}
		var err error
		switch {
		case table == 0 && id == 6:
			items, ok := entry.Value.([]any)
			if !ok {
				return fmt.Errorf("binding_destinations must be an array")
			}
			for i, item := range items {
				if err := seedMap(item, 2, nested); err != nil {
					return fmt.Errorf("destination %d: %w", i, err)
				}
			}
		case table == 0 && (id == 8 || id == 9):
			err = seedMap(entry.Value, 1, nested)
		case table == 1 && id == 3:
			err = seedMap(entry.Value, 3, nested)
		default:
			err = seedLeaf(entry.Value, nested, 0)
		}
		if err != nil {
			return fmt.Errorf("catalogue member %d: %w", id, err)
		}
	}
	return nil
}
func seedLeaf(input any, nested func(string, any) error, depth int) error {
	if depth > 256 {
		return fmt.Errorf("catalogue value nesting exceeds limit")
	}
	if err := rejectSeedValue(input, depth); err != nil {
		return err
	}
	return external(nested, "QueryValue", input)
}

func rejectSeedValue(input any, depth int) error {
	if depth > 256 {
		return fmt.Errorf("catalogue value nesting exceeds limit")
	}
	switch v := input.(type) {
	case msgpack.Map:
		return fmt.Errorf("nested unmodelled catalogue map")
	case msgpack.Ext:
		return fmt.Errorf("catalogue extension value is not representable")
	case []byte:
		return fmt.Errorf("catalogue binary leaf is not representable")
	case uint64:
		if v > (uint64(1)<<63)-1 {
			return fmt.Errorf("catalogue Big integer is not representable")
		}
	case []any:
		for _, item := range v {
			if err := rejectSeedValue(item, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
