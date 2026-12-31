package shamir

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/value"
)

// checkNamedSuccessShape checks a successful named reply against the response
// schema. Structs follow Rust's required/default member rules: omitted optional
// and defaulted members are accepted, while every other member is required.
func checkNamedSuccessShape(request *named.Request, root map[string]any) error {
	kind, _ := root["kind"].(string)
	if kind == "as_of_visibility_timeout" {
		return nil
	}
	tables, err := schema.Load()
	if err != nil {
		return namedShape("$.kind", "the named reply schema is available")
	}
	dbReply := tables.Type("DbResponse")
	variant := dbReply.Variant(kind)
	if variant == nil {
		return namedShape("$.kind", "the reply kind is in the response schema")
	}
	if kind == "repl" {
		return checkNamedReplReply(tables, request, root)
	}
	if kind == "batch" || kind == "tx_batch" {
		return checkNamedBatchReply(request, tables, root)
	}
	if variant.Shape == schema.ShapeNewtype {
		if len(variant.Members.All()) != 1 {
			return namedShape("$", "the response schema has one reply payload")
		}
		return checkNamedRefAtRoot(variant.Members.All()[0].Type, root, "$")
	}
	if variant.Shape == schema.ShapeStruct {
		return checkNamedStruct(variant.Members, root, "$", variant.Flags.Strict, "kind")
	}
	return nil
}

func checkNamedReplReply(tables *schema.Tables, request *named.Request, root map[string]any) error {
	requestVariant, _ := request.Get("variant").(string)
	responseVariant, ok := root["variant"].(string)
	if !ok || responseVariant == "" {
		return namedShape("$.variant", "a replication reply names its variant")
	}
	if responseVariant != "error" && responseVariant != requestVariant {
		return namedShape("$.variant", fmt.Sprintf("replication %s does not answer %s", responseVariant, requestVariant))
	}
	replies := tables.Type("ReplResponse")
	variant := replies.Variant(responseVariant)
	if variant == nil {
		return namedShape("$.variant", "the replication reply variant is in the response schema")
	}
	return checkNamedStruct(variant.Members, root, "$", variant.Flags.Strict, "kind")
}

// checkNamedRefAtRoot reads a newtype payload whose struct members are flattened
// beside the root kind in the named form.
func checkNamedRefAtRoot(ref *schema.Ref, root map[string]any, at string) error {
	for ref.Op == schema.OpNamed && ref.Type.Kind == schema.KindNewtype {
		members := ref.Type.Members.All()
		if len(members) != 1 {
			return namedShape(at, "a reply newtype has one payload")
		}
		ref = members[0].Type
	}
	if ref.Op == schema.OpNamed && ref.Type.Kind == schema.KindStruct {
		return checkNamedStruct(ref.Type.Members, root, at, ref.Type.Flags.Strict, "kind")
	}
	return checkNamedRef(ref, root, at)
}

func checkNamedStruct(members schema.Members, raw map[string]any, at string, strict bool, allowed ...string) error {
	known := make(map[string]bool, len(members.All())+len(allowed))
	for _, member := range members.All() {
		known[member.Name] = true
	}
	for _, name := range allowed {
		known[name] = true
	}
	for _, member := range members.All() {
		if member.Retired {
			continue
		}
		path := at + "." + member.Name
		given, exists := raw[member.Name]
		if !exists {
			if !member.Optional && member.Default == nil {
				return namedShape(path, "the reply has this required member")
			}
			continue
		}
		if member.NonNil && given == nil {
			return namedShape(path, "the reply member is not null")
		}
		if err := checkNamedRef(member.Type, given, path); err != nil {
			return err
		}
	}
	if strict {
		for name := range raw {
			if !known[name] {
				return namedShape(at+"."+name, "the reply has no unknown member in this strict struct")
			}
		}
	}
	return nil
}

func checkNamedRef(ref *schema.Ref, raw any, at string) error {
	if ref.Op == schema.OpOption {
		if raw == nil {
			return nil
		}
		return checkNamedRef(ref.Item(), raw, at)
	}
	switch ref.Op {
	case schema.OpBool:
		if _, ok := raw.(bool); !ok {
			return namedShape(at, "the reply member is a boolean")
		}
	case schema.OpUnsigned:
		number, ok := namedUnsigned(raw)
		if !ok || number > ref.Max {
			return namedShape(at, fmt.Sprintf("the reply member is an unsigned integer no greater than %d", ref.Max))
		}
	case schema.OpSigned:
		view, err := tree.Look(raw, &tree.Place{})
		if err != nil || view.Kind != tree.Int {
			return namedShape(at, "the reply member is a signed 64-bit integer")
		}
	case schema.OpFloat32, schema.OpFloat64:
		view, err := tree.Look(raw, &tree.Place{})
		if err != nil || view.Kind < tree.Int || view.Kind > tree.Whole {
			return namedShape(at, "the reply member is a number")
		}
	case schema.OpString:
		if _, ok := raw.(string); !ok {
			return namedShape(at, "the reply member is text")
		}
	case schema.OpBytes, schema.OpByteArray, schema.OpByteSeq:
		view, err := tree.Look(raw, &tree.Place{})
		if err != nil {
			return namedShape(at, "the reply member is bytes")
		}
		if view.Kind == tree.Bytes {
			if ref.Op == schema.OpByteArray && len(view.Bytes) != ref.Len {
				return namedShape(at, "the reply member has the required byte count")
			}
			return nil
		}
		if ref.Op == schema.OpByteSeq {
			if _, ok := raw.([]any); ok {
				return nil
			}
		}
		if ref.Op == schema.OpByteArray {
			if values, ok := raw.([]any); ok && len(values) == ref.Len {
				for i, item := range values {
					if number, valid := namedUnsigned(item); !valid || number > math.MaxUint8 {
						return namedShape(fmt.Sprintf("%s[%d]", at, i), "a byte is an unsigned integer")
					}
				}
				return nil
			}
		}
		return namedShape(at, "the reply member is bytes")
	case schema.OpNonZeroText:
		number, ok := namedUnsigned(raw)
		if !ok || number == 0 {
			return namedShape(at, "the reply member is a nonzero unsigned integer")
		}
	case schema.OpFixedBytes:
		view, err := tree.Look(raw, &tree.Place{})
		if err != nil || view.Kind != tree.Bytes || len(view.Bytes) != ref.Len {
			return namedShape(at, "the reply member is bytes of the required length")
		}
	case schema.OpList, schema.OpFixed:
		items, ok := raw.([]any)
		if ref.Op == schema.OpList && ref.Item().Op == schema.OpUnsigned && ref.Item().Max == math.MaxUint8 {
			if view, err := tree.Look(raw, &tree.Place{}); err == nil && view.Kind == tree.Bytes {
				return nil
			}
		}
		if !ok || ref.Op == schema.OpFixed && len(items) != ref.Len {
			return namedShape(at, "the reply member is an array of the required shape")
		}
		for i, item := range items {
			if err := checkNamedRef(ref.Item(), item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case schema.OpTuple:
		items, ok := raw.([]any)
		if !ok || len(items) != len(ref.Args) {
			return namedShape(at, "the reply member is a tuple of the required shape")
		}
		for i, item := range items {
			if err := checkNamedRef(ref.Args[i], item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case schema.OpMap:
		members, ok := namedReplyMembers(raw)
		if !ok {
			return namedShape(at, "the reply member is an object map")
		}
		for key, item := range members {
			if err := checkNamedRef(ref.Args[1], item, at+"["+strconv.Quote(key)+"]"); err != nil {
				return err
			}
		}
	case schema.OpNamed:
		return checkNamedType(ref.Type, raw, at)
	}
	return nil
}

func checkNamedType(typ *schema.Type, raw any, at string) error {
	if typ.Name == "WireFault" {
		return checkNamedFault(raw, at)
	}
	if typ.Name == "VisibilityState" {
		if err := checkNamedPendingVisibility(raw, at); err != nil {
			return err
		}
	}
	if typ.Name == "QueryResult" {
		return checkNamedQueryResult(typ, raw, at)
	}
	if typ.Name == "DdlOpStatus" {
		if err := checkNamedDdlOpStatus(raw, at); err != nil {
			return err
		}
	}
	if typ.Name == "TransactionInfo" {
		return checkNamedTransactionInfo(typ, raw, at)
	}
	if typ.Name == "QueryRecord" || typ.Name == "PackedValue" {
		return nil
	}
	switch typ.Kind {
	case schema.KindRule:
		return nil
	case schema.KindNewtype:
		members := typ.Members.All()
		if len(members) != 1 {
			return namedShape(at, "a reply newtype has one payload")
		}
		return checkNamedRef(members[0].Type, raw, at)
	case schema.KindStruct:
		members, ok := namedMembers(raw)
		if !ok {
			return namedShape(at, "the reply member is an object")
		}
		return checkNamedStruct(typ.Members, members, at, typ.Flags.Strict)
	case schema.KindEnum:
		return checkNamedEnum(typ, raw, at)
	}
	return nil
}

func checkNamedFault(raw any, at string) error {
	members, ok := namedMembers(raw)
	if !ok {
		members, ok = raw.(map[string]any)
	}
	if !ok {
		return namedShape(at, "the reply fault is an object")
	}
	known := map[string]bool{
		"code": true, "repo": true, "repo_slot": true, "path": true, "path_ids": true,
		"op_trace": true, "op_slots": true, "column": true, "column_slot": true,
		"row_index": true, "iteration_index": true, "grammar_member": true,
		"numeric_limit": true, "faults": true,
	}
	for name := range members {
		if !known[name] {
			return namedShape(at+"."+name, "the named fault has no unknown member")
		}
	}
	if code, ok := members["code"].(string); !ok || code == "" {
		return namedShape(at+".code", "the named fault code is text")
	}
	for _, name := range []string{"repo", "column"} {
		if rawValue, given := members[name]; given {
			if _, ok := rawValue.(string); !ok {
				return namedShape(at+"."+name, "the named fault member is text")
			}
		}
	}
	for _, name := range []string{"repo_slot", "column_slot", "row_index", "iteration_index", "grammar_member", "numeric_limit"} {
		if rawValue, given := members[name]; given {
			if _, ok := namedUnsigned(rawValue); !ok {
				return namedShape(at+"."+name, "the named fault member is an unsigned integer")
			}
		}
	}
	for _, name := range []string{"path_ids", "op_slots"} {
		if rawValue, given := members[name]; given {
			items, ok := rawValue.([]any)
			if !ok {
				return namedShape(at+"."+name, "the named fault member is an array")
			}
			for i, item := range items {
				if _, ok := namedUnsigned(item); !ok {
					return namedShape(fmt.Sprintf("%s.%s[%d]", at, name, i), "the named fault item is an unsigned integer")
				}
			}
		}
	}
	for _, name := range []string{"path", "op_trace"} {
		if rawValue, given := members[name]; given {
			items, ok := rawValue.([]any)
			if !ok {
				return namedShape(at+"."+name, "the named fault member is an array")
			}
			for i, item := range items {
				if name == "path" && item == nil {
					continue
				}
				if _, ok := item.(string); !ok {
					return namedShape(fmt.Sprintf("%s.%s[%d]", at, name, i), "the named fault item is text")
				}
			}
		}
	}
	if rawFaults, given := members["faults"]; given {
		faults, ok := rawFaults.([]any)
		if !ok {
			return namedShape(at+".faults", "the named fault members are an array")
		}
		for i, fault := range faults {
			if err := checkNamedFault(fault, fmt.Sprintf("%s.faults[%d]", at, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkNamedEnum(typ *schema.Type, raw any, at string) error {
	if typ.Name == "WireFaultCode" {
		number, ok := namedUnsigned(raw)
		if !ok || typ.VariantAt(number) == nil {
			return namedShape(at, "the reply member is a known numeric wire fault code")
		}
		return nil
	}
	if typ.Form.Untagged {
		return nil
	}
	if typ.Form.Inline {
		members, ok := namedMembers(raw)
		if !ok {
			return namedShape(at, "the inline reply enum is an object")
		}
		name, ok := members["kind"].(string)
		variant := namedVariant(typ, name)
		if !ok || variant == nil {
			return namedShape(at+".kind", "the inline reply enum names a known variant")
		}
		return checkNamedVariant(typ, variant, members, at)
	}
	if typ.Form.Tag != "" {
		members, ok := namedMembers(raw)
		if !ok {
			return namedShape(at, "the reply enum is an object")
		}
		name, ok := members[typ.Form.Tag].(string)
		variant := namedVariant(typ, name)
		if !ok || variant == nil {
			return namedShape(at+"."+typ.Form.Tag, "the reply enum names a known variant")
		}
		return checkNamedVariant(typ, variant, members, at)
	}
	name, ok := raw.(string)
	if ok {
		variant := namedVariant(typ, name)
		if variant != nil {
			if variant.Shape == schema.ShapeUnit {
				return nil
			}
		}
	}
	members, object := namedMembers(raw)
	if object && len(members) == 1 {
		for name, payload := range members {
			variant := namedVariant(typ, name)
			if variant == nil {
				return namedShape(at, "the reply member names a known enum variant")
			}
			return checkNamedVariantPayload(typ, variant, payload, at+"."+name)
		}
	}
	return namedShape(at, "the reply member names a known enum variant")
}

func namedVariant(typ *schema.Type, name string) *schema.Variant {
	if typ.Name == "DdlOpState" {
		return typ.Variant(name)
	}
	for _, variant := range typ.Variants() {
		if normalizedVariantName(variant.Name) == normalizedVariantName(name) {
			return variant
		}
	}
	return nil
}

func normalizedVariantName(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

func checkNamedVariant(typ *schema.Type, variant *schema.Variant, members map[string]any, at string) error {
	if variant.Shape == schema.ShapeUnit {
		return nil
	}
	if variant.Shape == schema.ShapeNewtype {
		if len(variant.Members.All()) != 1 {
			return namedShape(at, "an enum newtype has one payload")
		}
		payload := members[variant.Members.All()[0].Name]
		return checkNamedRef(variant.Members.All()[0].Type, payload, at+"."+variant.Members.All()[0].Name)
	}
	return checkNamedStruct(variant.Members, members, at, variant.Flags.Strict, typ.Form.Tag, "kind")
}

func checkNamedVariantPayload(typ *schema.Type, variant *schema.Variant, payload any, at string) error {
	switch variant.Shape {
	case schema.ShapeUnit:
		if payload != nil {
			return namedShape(at, "a unit enum variant has no payload")
		}
		return nil
	case schema.ShapeNewtype:
		if len(variant.Members.All()) == 1 {
			return checkNamedRef(variant.Members.All()[0].Type, payload, at)
		}
	case schema.ShapeStruct:
		members, ok := namedMembers(payload)
		if ok {
			return checkNamedStruct(variant.Members, members, at, variant.Flags.Strict, typ.Form.Tag, "kind")
		}
	}
	return namedShape(at, "the enum variant has its schema payload")
}

func namedUnsigned(raw any) (uint64, bool) {
	if _, taggedBig := raw.(big.Int); taggedBig {
		return 0, false
	}
	if _, taggedBig := raw.(*big.Int); taggedBig {
		return 0, false
	}
	if object, ok := raw.(value.Object); ok && len(object) == 1 && object[0].Name == "$big" {
		return 0, false
	}
	view, err := tree.Look(raw, &tree.Place{})
	if err != nil {
		return 0, false
	}
	switch view.Kind {
	case tree.Int:
		if view.Int >= 0 {
			return uint64(view.Int), true
		}
	case tree.Uint:
		return view.Uint, true
	case tree.Big:
		number, ok := new(big.Int).SetString(view.Text, 10)
		if ok && number.Sign() >= 0 && number.IsUint64() {
			return number.Uint64(), true
		}
	}
	return 0, false
}

func checkNamedBatchReply(request *named.Request, tables *schema.Tables, root map[string]any) error {
	response, ok := namedMembers(root["response"])
	if !ok {
		return namedShape("$.response", "a batch reply has an object response")
	}
	rawID, givenID := response["id"]
	if !givenID {
		return namedShape("$.response.id", "the batch response has its required id")
	}
	requestID := request.Get("batch", "id")
	if textID, isText := requestID.(string); isText {
		got, isText := rawID.(string)
		if !isText || got != textID {
			return namedShape("$.response.id", "the batch response id matches the request")
		}
	} else {
		got, valid := namedUnsigned(rawID)
		want, wanted := namedUnsigned(requestID)
		if !valid || !wanted || got != want {
			return namedShape("$.response.id", "the batch response id matches the request")
		}
	}
	aliases := make(map[string]struct{}, len(request.Operations()))
	for _, operation := range request.Operations() {
		aliases[operation.Alias] = struct{}{}
	}
	checkAlias := func(alias, at string) error {
		if _, found := aliases[alias]; !found {
			return namedShape(at, "the reply names no operation with this alias")
		}
		return nil
	}
	for _, member := range tables.Type("BatchResponse").Members.All() {
		if member.Name == "id" || member.Name == "results" {
			continue
		}
		path := "$.response." + member.Name
		raw, given := response[member.Name]
		if !given {
			if !member.Optional && member.Default == nil {
				return namedShape(path, "the batch response has this required member")
			}
			continue
		}
		if member.Name != "execution_plan" {
			if err := checkNamedRef(member.Type, raw, path); err != nil {
				return err
			}
		}
	}
	if rawPlan, given := response["execution_plan"]; given {
		plan, ok := rawPlan.([]any)
		if !ok {
			return namedShape("$.response.execution_plan", "the batch execution plan is an array of alias arrays")
		}
		for turn, rawAliases := range plan {
			aliases, ok := rawAliases.([]any)
			if !ok {
				return namedShape(fmt.Sprintf("$.response.execution_plan[%d]", turn), "an execution turn is an array of aliases")
			}
			for item, rawAlias := range aliases {
				alias, ok := rawAlias.(string)
				at := fmt.Sprintf("$.response.execution_plan[%d][%d]", turn, item)
				if !ok {
					return namedShape(at, "an execution plan alias is text")
				}
				if err := checkAlias(alias, at); err != nil {
					return err
				}
			}
		}
	}
	if rawProvenance, given := response["edge_provenance"]; given {
		provenance, ok := namedReplyMembers(rawProvenance)
		if !ok {
			return namedShape("$.response.edge_provenance", "edge provenance is an object map")
		}
		for alias, rawDependencies := range provenance {
			outerAt := "$.response.edge_provenance[" + strconv.Quote(alias) + "]"
			if err := checkAlias(alias, outerAt); err != nil {
				return err
			}
			dependencies, ok := namedReplyMembers(rawDependencies)
			if !ok {
				return namedShape(outerAt, "edge provenance dependencies are an object map")
			}
			for dependency := range dependencies {
				if err := checkAlias(dependency, outerAt+"["+strconv.Quote(dependency)+"]"); err != nil {
					return err
				}
			}
		}
	}
	return checkResultAliases(response["results"], request.Operations(), "$.response.results", tables.Type("QueryResult"))
}

func checkNamedQueryResult(typ *schema.Type, raw any, at string) error {
	members, ok := namedMembers(raw)
	if !ok {
		members, ok = raw.(map[string]any)
	}
	if !ok {
		return namedShape(at, "the reply member is an object")
	}
	if err := checkNamedStruct(typ.Members, members, at, typ.Flags.Strict); err != nil {
		return err
	}
	if opID, given := members["op_id"]; given && opID != nil {
		text, ok := opID.(string)
		if !ok {
			return namedShape(at+".op_id", "the operation id is a record id in text")
		}
		if _, err := value.ParseRecordID(text); err != nil {
			return namedShape(at+".op_id", "the operation id is a valid record id")
		}
	}
	if receipt, given := members["receipt"]; given && receipt == nil {
		return namedShape(at+".receipt", "a present transaction receipt is not null")
	}
	if corrupt, given := members["corrupt_records"]; given {
		return checkCorruptRecords(corrupt, at+".corrupt_records")
	}
	return nil
}

func checkNamedTransactionInfo(typ *schema.Type, raw any, at string) error {
	members, ok := namedMembers(raw)
	if !ok {
		members, ok = raw.(map[string]any)
	}
	if !ok {
		return namedShape(at, "the reply member is an object")
	}
	if visibility, given := members["visibility"]; given && visibility == nil {
		return namedShape(at+".visibility", "a present visibility observation is not null")
	}
	for _, member := range typ.Members.All() {
		given, exists := members[member.Name]
		if exists && member.Type.Op == schema.OpUnsigned {
			if _, valid := namedUnsigned(given); !valid {
				return namedShape(at+"."+member.Name, "the reply member is an unsigned integer")
			}
		}
		if member.Name == "status" {
			status, ok := given.(string)
			if !exists || !ok || status != "committed" {
				return namedShape(at+".status", "a successful reply has a committed transaction")
			}
			continue
		}
		if !exists {
			if member.Name == "visibility" || member.Optional || member.Default != nil {
				continue
			}
			return namedShape(at+"."+member.Name, "the reply has this required member")
		}
		if member.Name == "reason" {
			if given != nil {
				return namedShape(at+".reason", "a committed transaction has no abort reason")
			}
			continue
		}
		if member.Name == "error" {
			if given != nil {
				if _, ok := given.(string); !ok {
					return namedShape(at+".error", "a transaction warning is a code in text")
				}
			}
			continue
		}
		if err := checkNamedRef(member.Type, given, at+"."+member.Name); err != nil {
			return err
		}
	}
	return nil
}

func checkNamedPendingVisibility(raw any, at string) error {
	members, ok := namedMembers(raw)
	if !ok {
		members, ok = raw.(map[string]any)
	}
	if !ok {
		return namedShape(at, "the reply member is a visibility object")
	}
	state, ok := members["state"].(string)
	if !ok {
		return namedShape(at+".state", "the visibility state is a canonical variant")
	}
	switch state {
	case "visible":
		for name := range members {
			if name != "state" {
				return namedShape(at+"."+name, "visible visibility has no additional members")
			}
		}
		return nil
	case "pending":
		for name := range members {
			if name != "state" && name != "visible_through" && name != "blocking_version" && name != "reason" {
				return namedShape(at+"."+name, "pending visibility has no unknown member")
			}
		}
		reason, ok := members["reason"].(string)
		if !ok || reason != "timeout" && reason != "reopen_required" {
			return namedShape(at+".reason", "the pending visibility reason is a canonical variant")
		}
		return checkNamedPendingVersions(members["visible_through"], members["blocking_version"], at)
	default:
		return namedShape(at+".state", "the visibility state is a canonical variant")
	}
}

func checkNamedDdlOpStatus(raw any, at string) error {
	members, ok := namedMembers(raw)
	if !ok {
		members, ok = raw.(map[string]any)
	}
	if !ok {
		return namedShape(at, "the DDL operation status is an object")
	}
	text, ok := members["op_id"].(string)
	if !ok {
		return namedShape(at+".op_id", "the operation id is a record id in text")
	}
	if _, err := value.ParseRecordID(text); err != nil {
		return namedShape(at+".op_id", "the operation id is a valid record id")
	}
	return nil
}

func checkNamedPendingVersions(visibleRaw, blockingRaw any, at string) error {
	visible, visibleOK := namedUnsigned(visibleRaw)
	blocking, blockingOK := namedUnsigned(blockingRaw)
	if !visibleOK {
		return namedShape(at+".visible_through", "the visible version is an unsigned integer")
	}
	if !blockingOK {
		return namedShape(at+".blocking_version", "the blocking version is an unsigned integer")
	}
	if blocking == 0 || visible == math.MaxUint64 || visible+1 != blocking {
		return namedShape(at+".blocking_version", "the blocking version follows the visible one")
	}
	return nil
}

func checkResultAliases(raw any, operations []named.Operation, at string, queryResult *schema.Type) error {
	results, ok := namedReplyMembers(raw)
	if !ok {
		return namedShape(at, "a batch reply has an object results")
	}
	byAlias := make(map[string]named.Operation, len(operations))
	for _, operation := range operations {
		byAlias[operation.Alias] = operation
	}
	for alias, rawResult := range results {
		operation, found := byAlias[alias]
		resultAt := at + "[" + strconv.Quote(alias) + "]"
		if !found {
			return namedShape(resultAt, "the reply names no operation with this alias")
		}
		if err := checkNamedRef(&schema.Ref{Op: schema.OpNamed, Type: queryResult}, rawResult, resultAt); err != nil {
			return err
		}
		members, ok := namedMembers(rawResult)
		if !ok {
			return namedShape(resultAt, "an operation result is an object")
		}
		value, given := members["value"]
		if operation.Name == "batch" {
			if !given {
				records, hasRecords := members["records"].([]any)
				if members["skipped"] == true && hasRecords && len(records) == 0 {
					continue
				}
				return namedShape(resultAt+".value", "a nested batch result has results")
			}
			if err := checkResultAliases(value, operation.Operations, resultAt+".value", queryResult); err != nil {
				return err
			}
		}
		if operation.Name == "for_each" {
			if !given {
				records, hasRecords := members["records"].([]any)
				if members["skipped"] == true && hasRecords && len(records) == 0 {
					continue
				}
				return namedShape(resultAt+".value", "a loop result is an array of objects")
			}
			turns, ok := value.([]any)
			if !ok {
				return namedShape(resultAt+".value", "a loop result is an array of objects")
			}
			for i, turn := range turns {
				turnAt := fmt.Sprintf("%s.value[%d]", resultAt, i)
				if err := checkResultAliases(turn, operation.Operations, turnAt, queryResult); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func checkCorruptRecords(raw any, at string) error {
	records, ok := raw.([]any)
	if !ok {
		return namedShape(at, "corrupt records are an array")
	}
	for i, rawRecord := range records {
		recordAt := fmt.Sprintf("%s[%d]", at, i)
		record, ok := namedMembers(rawRecord)
		if !ok {
			return namedShape(recordAt, "a corrupt record is an object")
		}
		if _, ok := record["table"].(string); !ok {
			return namedShape(recordAt+".table", "a corrupt record names its table")
		}
		id, ok := record["id"].(string)
		if !ok {
			return namedShape(recordAt+".id", "a corrupt record names its id")
		}
		if _, err := value.ParseRecordID(id); err != nil {
			return namedShape(recordAt+".id", "a corrupt record has a valid record id")
		}
	}
	return nil
}
