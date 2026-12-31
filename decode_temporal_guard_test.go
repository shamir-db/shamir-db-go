package shamir

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestTemporalReceiptFieldsMatchWireDictionary(t *testing.T) {
	receiptFields := make(map[string]bool)
	entries, err := os.ReadDir("receipt")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, "receipt/"+name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			field, ok := node.(*ast.Field)
			if !ok {
				return true
			}
			if field.Tag == nil {
				if isTemporalType(field.Type) {
					t.Errorf("temporal receipt field at %s has no shamir tag", fset.Position(field.Pos()))
				}
				if isTimeType(field.Type) {
					t.Errorf("time.Time receipt field at %s has no timestamp wire name", fset.Position(field.Pos()))
				}
				return true
			}
			tag, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				if isTemporalType(field.Type) {
					t.Errorf("invalid tag at %s: %v", fset.Position(field.Tag.Pos()), err)
				}
				return true
			}
			name := strings.SplitN(reflect.StructTag(tag).Get("shamir"), ",", 2)[0]
			if isTimeType(field.Type) != isTimestampField(name) {
				t.Errorf("receipt field %q at %s has time.Time/timestamp mismatch", name, fset.Position(field.Pos()))
			}
			if !isTemporalType(field.Type) {
				return true
			}
			if name == "" || name == "-" {
				t.Errorf("temporal receipt field at %s has no wire name", fset.Position(field.Pos()))
				return true
			}
			receiptFields[name] = true
			return true
		})
	}

	// These are temporal wire fields outside ordinary receipt struct fields.
	receiptFields["expires_at_ns"] = true
	receiptFields["completed_at_restart"] = true
	for name := range receiptFields {
		if !temporalFieldNames[name] {
			t.Errorf("receipt temporal field %q is absent from the conversion list", name)
		}
	}
	for name := range temporalFieldNames {
		if !receiptFields[name] {
			t.Errorf("conversion field %q is absent from receipt types and explicit wire fields", name)
		}
	}

	const dictionaryPath = "testdata/contract/docs/guide-docs/client-server-protocol-spec/wire-dictionary.json"
	data, err := os.ReadFile(dictionaryPath)
	if err != nil {
		t.Fatal(err)
	}
	var dictionary any
	if err := json.Unmarshal(data, &dictionary); err != nil {
		t.Fatal(err)
	}
	wireFields := make(map[string]bool)
	var collectFields func(any)
	collectFields = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, member := range value {
				if key == "fields" {
					if fields, ok := member.([]any); ok {
						for _, item := range fields {
							if field, ok := item.(map[string]any); ok {
								if wire, ok := field["wire"].(string); ok {
									wireFields[wire] = true
								}
							}
						}
					}
				}
				collectFields(member)
			}
		case []any:
			for _, member := range value {
				collectFields(member)
			}
		}
	}
	collectFields(dictionary)

	const adminReplyMembersPath = "testdata/contract/crates/query/shamir-query-types/test-vectors/admin_reply_members.json"
	adminReplyMembersData, err := os.ReadFile(adminReplyMembersPath)
	if err != nil {
		t.Fatal(err)
	}
	var adminReplyMembers struct {
		JournalHold []string `json:"journal_hold"`
	}
	if err := json.Unmarshal(adminReplyMembersData, &adminReplyMembers); err != nil {
		t.Fatal(err)
	}
	for _, name := range adminReplyMembers.JournalHold {
		wireFields[name] = true
	}

	outsideReceiptConversionTemporalWireFields := map[string]bool{
		// Request parameters (wait, timeout, execution limit, age scope, log bounds) are not receipt conversions;
		// execution_time_us is a reply field converted separately by reply.go's microseconds helper.
		"wait_ms": true, "execution_time_us": true, "max_execution_time_secs": true, "timeout_ms": true,
		"age_secs": true, "from_time_ns": true, "through_time_ns": true,
	}
	for name := range outsideReceiptConversionTemporalWireFields {
		if !wireFields[name] {
			t.Errorf("outside-receipt-conversion temporal exception %q is absent from %s", name, dictionaryPath)
		}
	}
	for name := range temporalWireFieldsMissingConversion(wireFields, outsideReceiptConversionTemporalWireFields) {
		t.Errorf("temporal-suffix wire field %q is absent from the conversion list", name)
	}

	for name := range receiptFields {
		if !wireFields[name] {
			t.Errorf("temporal field %q is absent from wire fields in %s (including journal_hold fields from %s)", name, dictionaryPath, adminReplyMembersPath)
		}
	}
}

func temporalWireFieldsMissingConversion(wireFields, outsideReceiptConversion map[string]bool) map[string]bool {
	missing := make(map[string]bool)
	for name := range wireFields {
		if outsideReceiptConversion[name] || temporalFieldNames[name] {
			continue
		}
		for _, suffix := range []string{
			"_ms", "_millis", "_milliseconds", "_us", "_micros", "_microseconds",
			"_ns", "_nanos", "_nanoseconds", "_sec", "_secs", "_second", "_seconds",
		} {
			if strings.HasSuffix(name, suffix) {
				missing[name] = true
				break
			}
		}
	}
	return missing
}

func TestTemporalWireSuffixGuardFindsSyntheticMember(t *testing.T) {
	fields := map[string]bool{"expires_in_secs": true, "wait_ms": true}
	outsideReceiptConversion := map[string]bool{"wait_ms": true}
	if missing := temporalWireFieldsMissingConversion(fields, outsideReceiptConversion); len(missing) != 0 {
		t.Fatalf("current fields unexpectedly fail suffix guard: %v", missing)
	}
	fields["synthetic_deadline_seconds"] = true
	if missing := temporalWireFieldsMissingConversion(fields, outsideReceiptConversion); !missing["synthetic_deadline_seconds"] {
		t.Fatal("synthetic temporal wire field was not detected")
	}
}

func isTimeType(expr ast.Expr) bool {
	for {
		switch typ := expr.(type) {
		case *ast.StarExpr:
			expr = typ.X
		case *ast.ParenExpr:
			expr = typ.X
		case *ast.SelectorExpr:
			pkg, ok := typ.X.(*ast.Ident)
			return ok && pkg.Name == "time" && typ.Sel.Name == "Time"
		default:
			return false
		}
	}
}

func isTemporalType(expr ast.Expr) bool {
	for {
		switch typ := expr.(type) {
		case *ast.StarExpr:
			expr = typ.X
		case *ast.ParenExpr:
			expr = typ.X
		case *ast.SelectorExpr:
			pkg, ok := typ.X.(*ast.Ident)
			return ok && pkg.Name == "time" && (typ.Sel.Name == "Time" || typ.Sel.Name == "Duration")
		default:
			return false
		}
	}
}
