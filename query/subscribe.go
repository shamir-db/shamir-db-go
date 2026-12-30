package query

import (
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// EventMask says which changes of a table are watched.
type EventMask string

// The changes of a table.
const (
	// AllChanges are what a Source watches when On says nothing.
	AllChanges EventMask = "all"
	// Puts are new and changed records.
	Puts EventMask = "put"
	// Deletes are removed records.
	Deletes EventMask = "delete"
)

// Source is a table whose changes are watched.
type Source struct {
	mistake
	table  table
	where  *Filter
	events EventMask
}

// Watch watches a table of the repository `main`, for Subscribe.
func Watch(name string) Source {
	s := Source{events: AllChanges}
	s.table = s.start(name, "table")
	return s
}

// Repo watches the table of this name in another repository. All sources of one
// subscription are in the same one.
func (s Source) Repo(name string) Source {
	s.inRepo(&s.table, name)
	return s
}

// On watches only this kind of change.
func (s Source) On(events EventMask) Source {
	if events == "" {
		s.note(form.Refuse("the kind of change is empty"), "events")
	}
	s.events = events
	return s
}

// Where adds conditions on the new state of a record; a removed record has none and is
// not asked. The server takes comparisons, In, NotIn, the questions for null and existence,
// and And, Or and Not of these.
func (s Source) Where(filters ...Filter) Source {
	s.where = s.add(s.where, filters, "filter")
	return s
}

func (s Source) part() form.Part {
	var o form.Object
	o.Fail(s.err)
	o.Put("table", s.table.part())
	if s.where != nil {
		o.Put("filter", s.where.part())
	}
	o.Set("events", string(s.events))
	return o.Part()
}

// SubscribeOp asks for the changes of tables from now on. The reply names the
// subscription, and the changes follow it one by one.
type SubscribeOp struct {
	mistake
	sources []any
	deliver any
	from    *uint64

	initial, incarnations bool
}

// Subscribe watches one or more tables. A change is delivered once, when any of the
// sources takes it.
func Subscribe(sources ...Source) SubscribeOp {
	op := SubscribeOp{sources: make([]any, len(sources))}
	if len(sources) == 0 {
		op.note(form.Refuse("there is no table to watch"), "subscribe")
	}
	for i, source := range sources {
		part := source.part()
		op.note(part.Err, form.Quote("watch", source.table.name))
		op.sources[i] = part.Tree
	}
	return op
}

// DeliverRecords delivers each change with the record. It is what a subscription does by
// itself; this step undoes another one of these.
func (op SubscribeOp) DeliverRecords() SubscribeOp {
	op.deliver = "records"
	return op
}

// DeliverKeys delivers the keys of the changed records only.
func (op SubscribeOp) DeliverKeys() SubscribeOp {
	op.deliver = "keys"
	return op
}

// DeliverBatch runs a batch for each change, as the user of the subscription, and
// delivers its results. In the batch Event is a part of the change.
func (op SubscribeOp) DeliverBatch(batch SubBatchOp) SubscribeOp {
	return op.deliverBy("batch", batch)
}

// DeliverCall calls a stored function for each change and delivers its result. Event is
// a part of the change.
func (op SubscribeOp) DeliverCall(call CallOp) SubscribeOp { return op.deliverBy("call", call) }

func (op SubscribeOp) deliverBy(kind string, inner Operation) SubscribeOp {
	part := inner.Operation()
	op.note(part.Err, "deliver")
	op.deliver = value.Object{{Name: kind, Value: part.Tree}}
	return op
}

// Initial delivers the records that match already before the changes.
func (op SubscribeOp) Initial() SubscribeOp {
	op.initial = true
	return op
}

// FromVersion delivers first what was committed after this version, as far as the
// journal of the repository goes back.
func (op SubscribeOp) FromVersion(version uint64) SubscribeOp {
	op.from = &version
	return op
}

// Incarnations names with each change which table of that name it belongs to, so that one
// that was dropped and created again shows.
func (op SubscribeOp) Incarnations() SubscribeOp {
	op.incarnations = true
	return op
}

// Operation is for the packages of this module.
func (op SubscribeOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	if op.sources == nil {
		o.Fail(form.Refuse("the subscription is empty: a SubscribeOp is made by Subscribe"))
	}
	o.Set("subscribe", op.sources)
	if op.deliver != nil {
		o.Set("deliver", op.deliver)
	}
	if op.initial {
		o.Set("initial", true)
	}
	if op.from != nil {
		o.Set("from_version", *op.from)
	}
	if op.incarnations {
		o.Set("incarnations", true)
	}
	return o.Part()
}

// UnsubscribeOp ends a subscription.
type UnsubscribeOp struct {
	id    uint64
	given bool
}

// Unsubscribe ends the subscription of this number, which the reply to Subscribe has.
func Unsubscribe(id uint64) UnsubscribeOp { return UnsubscribeOp{id: id, given: true} }

// Operation is for the packages of this module.
func (op UnsubscribeOp) Operation() form.Part {
	if !op.given {
		return form.Part{Err: form.Refuse("the operation is empty: an UnsubscribeOp is made by Unsubscribe")}
	}
	return form.Part{Tree: value.Object{{Name: "unsubscribe", Value: op.id}}}
}
