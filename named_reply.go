package shamir

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// ParseNamedReply reads one reply in the named JSON form. request is the named request
// it answers; its aliases and transaction rules are used to check the reply. A server
// refusal is returned as *Error, so errors.Is finds its Code and Error.Outcome says
// whether the request was applied. Unreadable, truncated, mismatched and over-limit
// replies are protocol errors with an unknown outcome.
//
// Values keep their wire types: large integers are int64 or uint64, floating-point
// values are float64 even when whole, and bytes are []byte. Decode can be used with
// the Reply or one of its Results just as it can with Fetch.
func ParseNamedReply(text []byte, request Request) (*Reply, error) {
	lowered, err := lower(request)
	if err != nil {
		return nil, err
	}
	protocol := func(err error) (*Reply, error) {
		place := ""
		if shape, ok := err.(*tree.Error); ok {
			place = shape.Path
		}
		return nil, &Error{Code: ErrProtocol, Message: err.Error(), Place: place, Outcome: OutcomeUnknown, Err: err}
	}
	root, err := tree.Parse(text)
	if err != nil {
		return protocol(err)
	}
	members, ok := namedMembers(root)
	if !ok {
		return protocol(namedShape("$.kind", "the reply is an object"))
	}
	kind, ok := members["kind"].(string)
	if !ok || kind == "" {
		return protocol(namedShape("$.kind", "a reply names itself in this member"))
	}
	values, err := replyValues(members, nil)
	if err != nil {
		return protocol(err)
	}
	rootValues, ok := values.(map[string]any)
	if !ok {
		return protocol(namedShape("$.kind", "the reply is an object"))
	}
	delete(rootValues, "kind")
	if kind != "error" && !namedReplyMatches(lowered, kind) {
		return protocol(namedShape("$.kind", fmt.Sprintf("%s is not a reply to %s", kind, lowered.Op())))
	}
	if kind == "error" || kind == "as_of_visibility_timeout" {
		if kind == "as_of_visibility_timeout" {
			if requested, given := rootValues["requested"]; given {
				if _, ok := namedUnsigned(requested); !ok {
					return protocol(namedShape("$.requested", "a version is an unsigned integer"))
				}
			}
			_, visibleGiven := rootValues["visible_through"]
			_, blockingGiven := rootValues["blocking_version"]
			if visibleGiven || blockingGiven {
				if err := checkNamedPendingVersions(rootValues["visible_through"], rootValues["blocking_version"], "$"); err != nil {
					return protocol(err)
				}
			}
		}
		failure, err := namedRefusal(kind, rootValues)
		if err != nil {
			return protocol(err)
		}
		return nil, failure
	}
	if err := namedCommitFailure(kind, rootValues, lowered.Operations()); err != nil {
		return protocol(err)
	}
	if err := checkNamedReply(lowered, members); err != nil {
		return protocol(err)
	}
	return namedReplyOf(kind, rootValues, lowered), nil
}

func namedShape(path, message string) error {
	return &tree.Error{Kind: tree.KindShape, Path: path, Message: message}
}

func namedMembers(node any) (map[string]any, bool) {
	object, ok := node.(value.Object)
	if !ok {
		return nil, false
	}
	members := make(map[string]any, len(object))
	for _, member := range object {
		members[member.Name] = member.Value
	}
	return members, true
}

// replyValues interprets the tags of section 12 without passing through float64
// for an integer. The tree parser has already bounded depth, size and member count.
func replyValues(node any, at *tree.Place) (any, error) {
	view, err := tree.Look(node, at)
	if err != nil {
		return nil, err
	}
	// Keep the width named by the tag, even where Look's ordinary integer
	// view would normalize it to a narrower Go type.
	if object, ok := node.(value.Object); ok && len(object) == 1 {
		switch object[0].Name {
		case "$i64":
			return view.Int, nil
		case "$u64":
			if view.Kind == tree.Uint {
				return view.Uint, nil
			}
			return uint64(view.Int), nil
		case "$big":
			integer, ok := new(big.Int).SetString(object[0].Value.(string), 10)
			if !ok {
				return nil, at.Refuse("the integer tag has no decimal value")
			}
			return *integer, nil
		}
	}
	switch view.Kind {
	case tree.Null:
		return nil, nil
	case tree.Bool:
		return view.Bool, nil
	case tree.Int:
		return view.Int, nil
	case tree.Uint:
		return view.Uint, nil
	case tree.Big:
		integer, ok := new(big.Int).SetString(view.Text, 10)
		if !ok {
			return nil, at.Refuse("the integer tag has no decimal value")
		}
		return *integer, nil
	case tree.Decimal:
		return value.Decimal(view.Text), nil
	case tree.Float, tree.Whole:
		return view.Float, nil
	case tree.Text:
		return view.Text, nil
	case tree.Bytes:
		data := make([]byte, len(view.Bytes))
		copy(data, view.Bytes)
		return data, nil
	case tree.Set:
		items := make([]any, len(view.Items))
		for i, item := range view.Items {
			inner, err := replyValues(item, at.Index(i))
			if err != nil {
				return nil, err
			}
			items[i] = inner
		}
		return items, nil
	case tree.List:
		items := make([]any, len(view.Items))
		for i, item := range view.Items {
			inner, err := replyValues(item, at.Index(i))
			if err != nil {
				return nil, err
			}
			items[i] = inner
		}
		return items, nil
	case tree.Object, tree.Map:
		members := make(map[string]any, view.Members.Len())
		for name, member := range view.Members.All() {
			inner, err := replyValues(member, at.Key(name))
			if err != nil {
				return nil, err
			}
			members[name] = inner
		}
		if view.Kind == tree.Object && len(members) == 1 {
			for name := range members {
				if strings.HasPrefix(name, "$") && name != "$unnamed" && name != "$fn" && name != "$ref" && name != "$expr" && name != "$cond" {
					return nil, at.Refuse("%q is not a tag of a reply", tree.Clip(name))
				}
			}
		}
		return members, nil
	default:
		return nil, at.Refuse("the reply has a value without a named form")
	}
}

func namedReplyMembers(node any) (map[string]any, bool) {
	object, isObject := node.(value.Object)
	if isObject && len(object) == 1 && object[0].Name == "$map" {
		if members, ok := namedMembers(object[0].Value); ok {
			return members, true
		}
		return nil, false
	}
	return namedMembers(node)
}

func checkNamedReply(lowered *named.Request, root map[string]any) error {
	kind, _ := root["kind"].(string)
	if kind == "error" {
		return nil
	}
	if !namedReplyMatches(lowered, kind) {
		return namedShape("$.kind", fmt.Sprintf("%s is not a reply to %s", kind, lowered.Op()))
	}
	if err := checkNamedSuccessShape(lowered, root); err != nil {
		return err
	}
	if kind == "cursor_page" && lowered.Op() == "fetch_next" {
		got, given := namedUnsigned(root["cursor_id"])
		want, wanted := namedUnsigned(lowered.Get("cursor_id"))
		if !given || !wanted || got != want {
			return namedShape("$.cursor_id", "the cursor page id matches the fetch request")
		}
	}
	return nil
}

// namedReplyMatches correlates root replies with request roots and distinguishes
// standalone operation replies from ordinary execute batch replies.
func namedReplyMatches(request *named.Request, kind string) bool {
	op := request.Op()
	operations := request.Operations()
	if op == "execute" && kind == "batch" {
		if len(operations) == 1 && operationReplyKinds[operations[0].Name] != "" {
			return false
		}
		return true
	}
	if op == "tx_execute" && kind == "tx_batch" {
		return true
	}
	if kind == "as_of_visibility_timeout" {
		if op != "execute" && op != "tx_execute" {
			return false
		}
		for name, entry := range request.Entries() {
			if name != "from" {
				continue
			}
			temporal, given := tree.Get(entry, "temporal")
			if !given {
				continue
			}
			members, ok := namedMembers(temporal)
			if ok && members["kind"] == "as_of" {
				return true
			}
		}
		return false
	}
	rootOps := map[string][]string{
		"pong": {"ping"}, "change_password_ok": {"change_password_verify"},
		"tx_rolled_back": {"tx_rollback"}, "user_created": {"create_scram_user"},
		"superuser_set": {"set_superuser"}, "replicator_set": {"set_replicator"},
		"tx_opened": {"tx_begin"}, "change_password_challenge": {"change_password_challenge"},
		"cursor_closed": {"cancel_cursor"}, "visibility_observed": {"wait_for_visibility"},
		"tx_committed": {"tx_commit"}, "ddl_op_status": {"get_ddl_op_status"},
		"status": {"status"}, "cursor_page": {"create_cursor", "fetch_next"},
		"record": {"get_record"}, "auth_keys_listed": {"list_auth_keys"},
		"auth_key_enrollment_challenge": {"begin_auth_key_enrollment"},
		"auth_key_added":                {"add_auth_key"}, "auth_key_revoked": {"revoke_auth_key"},
		"repl": {"repl"}, "sessions_ended": {"logout", "kick_sessions"},
		"rest_session_opened": {"open_rest_session"}, "rest_nonces_issued": {"issue_rest_nonces"},
	}
	for _, allowed := range rootOps[kind] {
		if op == allowed {
			return true
		}
	}
	if op == "execute" && len(operations) == 1 {
		return operationReplyKinds[operations[0].Name] == kind
	}
	return false
}

var operationReplyKinds = map[string]string{
	"reset_shape_stats": "shape_stats_reset", "cancel_request": "cancel_outcome",
	"cancel_tx": "cancel_outcome", "cancel_cursor_admin": "cancel_outcome",
	"list_shape_stats": "shape_stats_page", "list_activity": "activity_page",
	"read_log": "read_log", "read_audit": "read_audit", "server_metrics": "server_metrics",
}

func namedReplyOf(kind string, members map[string]any, request *named.Request) *Reply {
	reply := &Reply{Kind: kind, Members: members}
	operations := request.Operations()
	switch kind {
	case "batch", "tx_batch":
		response, _ := members["response"].(map[string]any)
		var transaction *transactionOutcome
		if kind == "tx_batch" {
			transaction = &transactionOutcome{}
		}
		results := namedResults(response["results"], operations, transaction)
		results.ID = response["id"]
		results.Plan = namedPlan(response["execution_plan"])
		results.EdgeProvenance = namedProvenance(response["edge_provenance"])
		results.Duration = microseconds(response["execution_time_us"])
		if transaction, ok := response["transaction"].(map[string]any); ok {
			results.Transaction = transactionOf(transaction)
		}
		reply.Results = results
	case "cursor_page":
		page, _ := members["page"].(map[string]any)
		reply.Page = namedResult("", page, nil, nil)
		reply.Cursor, reply.More = unsigned(members["cursor_id"]), members["has_more"] == true
	case "record":
		if record, ok := members["record"].(map[string]any); ok {
			reply.Page = &Result{Rows: []Row{namedRow(record)}}
		}
	}
	return reply
}

func namedResults(raw any, operations []named.Operation, transaction *transactionOutcome) *Results {
	members, _ := raw.(map[string]any)
	results := &Results{}
	if transaction != nil {
		results.txOutcome = transaction
		results.effects = outcome.ForOperation(named.Operation{Name: "batch", Operations: operations}, true)
	}
	for i := range operations {
		if resultMembers, ok := members[operations[i].Alias].(map[string]any); ok {
			result := namedResult(operations[i].Alias, resultMembers, &operations[i], transaction)
			namedPlainRecordValues(result, resultMembers, &operations[i])
			results.order = append(results.order, result)
		}
	}
	return results
}

func oneOrMany(values []any) any {
	switch len(values) {
	case 0:
		return nil
	case 1:
		return values[0]
	default:
		return values
	}
}

func namedPlainRecordValues(result *Result, members map[string]any, operation *named.Operation) {
	if _, hasValue := members["value"]; hasValue {
		return
	}
	records, ok := members["records"].([]any)
	if !ok {
		return
	}
	isData := operation == nil || namedDataOperation(operation.Name)
	var plain []any
	receiptTaken := false
	for _, record := range records {
		fields, isObject := record.(map[string]any)
		if isObject && isData {
			continue
		}
		if isObject && !isData && !receiptTaken {
			if result.Receipt == nil {
				result.Receipt = fields
			}
			receiptTaken = true
			continue
		}
		plain = append(plain, record)
	}
	if len(plain) > 0 {
		result.Value = oneOrMany(plain)
	}
}

func namedResult(alias string, members map[string]any, operation *named.Operation, transaction *transactionOutcome) *Result {
	result := &Result{Alias: alias, Skipped: members["skipped"] == true, OperationID: text(members["op_id"])}
	if transaction != nil {
		result.inTx = true
		result.txOutcome = transaction
		if operation != nil {
			result.effects = outcome.ForOperation(*operation, true)
		}
	}
	if records, ok := members["records"].([]any); ok {
		result.returned = operation != nil && operation.Name == "call" && len(records) == 0
		if operation == nil || namedDataOperation(operation.Name) {
			result.Rows = make([]Row, 0, len(records))
			var plain []any
			for _, record := range records {
				if row, ok := record.(map[string]any); ok {
					rowValue := namedRow(row)
					rowValue.txOutcome = result.txOutcome
					result.Rows = append(result.Rows, rowValue)
				} else {
					plain = append(plain, record)
				}
			}
			if len(plain) > 0 {
				result.Value = oneOrMany(plain)
			}
		} else if len(records) > 0 {
			result.Receipt, _ = records[0].(map[string]any)
		}
	}

	if value, ok := members["value"]; ok {
		if operation != nil && operation.Name == "batch" {
			result.Results = namedResults(value, operation.Operations, transaction)
		} else if operation != nil && operation.Name == "for_each" {
			if turns, ok := value.([]any); ok {
				result.Turns = make([]*Results, len(turns))
				for i, turn := range turns {
					result.Turns[i] = namedResults(turn, operation.Operations, transaction)
				}
			}
		} else {
			result.Value = value
			result.returned = operation != nil && operation.Name == "call"
		}
	}
	if page, ok := members["pagination"].(map[string]any); ok {
		result.Page = &PageInfo{Total: optional(page["total_count"]), Pages: optional(page["total_pages"]), Page: optional(page["current_page"]), Size: optional(page["page_size"]), HasNext: page["has_next"] == true, HasPrevious: page["has_prev"] == true}
	}
	if stats, ok := members["stats"].(map[string]any); ok {
		result.Stats = &Stats{Index: text(stats["index_used"]), Scanned: unsigned(stats["records_scanned"]), Returned: unsigned(stats["records_returned"]), Duration: microseconds(stats["execution_time_us"])}
	}
	if explain, ok := members["explain"].(map[string]any); ok {
		result.Explain = &Explain{Plan: text(explain["plan_type"]), Index: text(explain["index_used"]), Rows: optional(explain["estimated_rows"])}
	}
	if receipt, ok := members["receipt"].(map[string]any); ok {
		result.Transaction = transactionOf(receipt)
	}
	if versions, ok := members["versions"].([]any); ok {
		for _, version := range versions {
			result.Versions = append(result.Versions, unsigned(version))
		}
	}
	if corrupt, ok := members["corrupt_records"].([]any); ok {
		for _, raw := range corrupt {
			record, _ := raw.(map[string]any)
			result.Corrupt = append(result.Corrupt, CorruptRecord{Table: text(record["table"]), ID: recordID(text(record["id"]))})
		}
	}
	result.State, result.StateFault, result.CompletedAt = indexState(members["ddl_status"])
	return result
}

func namedDataOperation(name string) bool {
	switch name {
	case "from", "insert_into", "update", "set", "delete_from", "call":
		return true
	}
	return false
}

func namedRow(fields map[string]any) Row {
	out := make(map[string]any, len(fields))
	for name, field := range fields {
		out[name] = field
	}
	row := Row{Fields: out}
	if id, ok := out["_id"].(string); ok {
		if parsed, err := value.ParseRecordID(id); err == nil {
			row.ID = parsed
			delete(out, "_id")
		}
	}
	return row
}

func namedPlan(raw any) [][]string {
	turns, _ := raw.([]any)
	plan := make([][]string, 0, len(turns))
	for _, turn := range turns {
		aliases, _ := turn.([]any)
		line := make([]string, 0, len(aliases))
		for _, alias := range aliases {
			if name, ok := alias.(string); ok {
				line = append(line, name)
			}
		}
		plan = append(plan, line)
	}
	return plan
}

func namedProvenance(raw any) map[string]map[string]string {
	entries, _ := raw.(map[string]any)
	out := make(map[string]map[string]string, len(entries))
	for alias, rawEdges := range entries {
		edges, _ := rawEdges.(map[string]any)
		out[alias] = make(map[string]string, len(edges))
		for dependency, rawKind := range edges {
			if kind, ok := rawKind.(string); ok {
				out[alias][dependency] = kind
			}
		}
	}
	return out
}

func namedRefusal(kind string, members map[string]any) (*Error, error) {
	codeText, ok := members["code"].(string)
	if !ok {
		return nil, namedShape("$.code", "a refusal names its reason in this member")
	}

	left := OutcomeUnknown
	if rawOutcome, ok := members["outcome"].(string); ok {
		switch rawOutcome {
		case "not_applied":
			left = NotApplied
		case "applied":
			left = Applied
		}
	}
	if transaction, given := members["transaction"]; given && transaction != nil {
		status, ok := transaction.(map[string]any)
		if !ok {
			left = OutcomeUnknown
		} else {
			statusWord, ok := status["status"].(string)
			if !ok {
				left = OutcomeUnknown
			} else {
				switch statusWord {
				case "aborted":
					if left != NotApplied {
						left = OutcomeUnknown
					}
				case "committed":
					if left != Applied {
						left = OutcomeUnknown
					}
				default:
					left = OutcomeUnknown
				}
			}
		}
	}
	message, ok := members["message"].(string)
	if !ok {
		message = codeText
	}
	retryable, _ := members["retryable"].(bool)
	failure := &Error{Code: Code(codeText), Message: message, Outcome: left}
	failure.Retryable = retryable && left == NotApplied
	if raw, ok := members["fault"].(map[string]any); ok {
		failure.Fault = publicFault(raw)
	}
	if rawFaults, ok := members["faults"].([]any); ok {
		if failure.Fault == nil {
			failure.Fault = &Fault{Code: failure.Code}
		}
		for _, raw := range rawFaults {
			if item, ok := raw.(map[string]any); ok {
				if child := publicFault(item); child != nil {
					failure.Fault.Faults = append(failure.Fault.Faults, *child)
				}
			}
		}
	}
	if failure.Fault == nil {
		failure.Fault = &Fault{Code: failure.Code}
	}
	failure.Place = failure.Fault.place()
	if transaction, ok := members["transaction"].(map[string]any); ok {
		failure.Transaction = transactionOf(transaction)
	}
	if kind == "as_of_visibility_timeout" {
		failure.Requested = unsigned(members["requested"])
		failure.VisibleThrough = unsigned(members["visible_through"])
		failure.BlockingVersion = unsigned(members["blocking_version"])
	}
	return failure, nil
}

func publicFault(members map[string]any) *Fault {
	fault := &Fault{Code: Code(text(members["code"])), Repo: text(members["repo"]), Column: text(members["column"])}
	if fields, given := members["fields"]; given {
		fault.Path = namedStrings(fields)
	} else {
		fault.Path = namedStrings(members["path"])
	}
	fault.PathIDs = namedNumbers(members["path_ids"])
	if fault.PathIDs == nil {
		if items, ok := members["path"].([]any); ok && len(items) > 0 {
			numeric := true
			for _, item := range items {
				switch item.(type) {
				case int64, uint64:
				default:
					numeric = false
				}
			}
			if numeric {
				fault.PathIDs = namedNumbers(items)
				if _, given := members["fields"]; !given {
					fault.Path = nil
				}
			}
		}
	}
	fault.Operations = namedStrings(members["op_trace"])
	fault.Row = namedOptionalNumber(members["row_index"])
	fault.Turn = namedOptionalNumber(members["iteration_index"])
	fault.Limit = namedOptionalNumber(members["numeric_limit"])
	fault.Member = namedOptionalNumber(members["grammar_member"])
	if nested, ok := members["faults"].([]any); ok {
		for _, raw := range nested {
			if item, ok := raw.(map[string]any); ok {
				if child := publicFault(item); child != nil {
					fault.Faults = append(fault.Faults, *child)
				}
			}
		}
	}
	return fault
}

func namedStrings(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i], _ = item.(string)
	}
	return out
}
func namedNumbers(raw any) []uint64 {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]uint64, len(items))
	for i, item := range items {
		out[i] = unsigned(item)
	}
	return out
}
func namedOptionalNumber(raw any) *uint64 {
	if raw == nil {
		return nil
	}
	number := unsigned(raw)
	return &number
}

func namedCommitFailure(kind string, members map[string]any, operations []named.Operation) error {
	if kind == "tx_committed" {
		transaction, ok := members["transaction"]
		if !ok {
			transaction = nil
		}
		return requireNamedCommit(transaction, "$.transaction")
	}
	if kind != "batch" && kind != "tx_batch" {
		return nil
	}
	response, _ := members["response"].(map[string]any)
	if transaction, given := response["transaction"]; given {
		if err := requireNamedCommit(transaction, "$.response.transaction"); err != nil {
			return err
		}
	}
	results, _ := response["results"].(map[string]any)
	return namedReceiptFailures(results, operations, "$.response.results")
}

func namedReceiptFailures(results map[string]any, operations []named.Operation, at string) error {
	byAlias := make(map[string]named.Operation, len(operations))
	for _, operation := range operations {
		byAlias[operation.Alias] = operation
	}
	for alias, raw := range results {
		operation, found := byAlias[alias]
		if !found {
			continue
		}
		result, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		resultAt := at + "[" + strconv.Quote(alias) + "]"
		if receipt, given := result["receipt"]; given {
			if err := requireNamedCommit(receipt, resultAt+".receipt"); err != nil {
				return err
			}
		}
		value := result["value"]
		switch operation.Name {
		case "batch":
			if nested, ok := value.(map[string]any); ok {
				if err := namedReceiptFailures(nested, operation.Operations, resultAt+".value"); err != nil {
					return err
				}
			}
		case "for_each":
			if turns, ok := value.([]any); ok {
				for turn, rawTurn := range turns {
					if nested, ok := rawTurn.(map[string]any); ok {
						turnAt := fmt.Sprintf("%s.value[%d]", resultAt, turn)
						if err := namedReceiptFailures(nested, operation.Operations, turnAt); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func requireNamedCommit(transaction any, path string) error {
	members, ok := transaction.(map[string]any)
	if !ok {
		return namedShape(path+".status", "a successful reply has a transaction receipt")
	}
	status, ok := members["status"].(string)
	if !ok || status != "committed" {
		return namedShape(path+".status", "a reply of success tells of a committed transaction only")
	}
	return nil
}
