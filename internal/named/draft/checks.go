package draft

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// OneOf takes a word that has to be one of its type.
func OneOf[Word ~string](given Word, known ...Word) form.Part {
	if slices.Contains(known, given) {
		return form.Part{Tree: string(given)}
	}
	words := make([]string, len(known))
	for i, word := range known {
		words[i] = string(word)
	}
	return form.Part{Err: form.Refuse("%s is not one of %s", tree.Quote(string(given)), strings.Join(words, ", "))}
}

// Name takes one name of the caller; what says whose it is.
func Name(name, what string) form.Part { return form.Part{Tree: name, Err: form.Name(name, what)} }

// Names takes names of the caller; what says whose each of them is.
func Names(given []string, what string) form.Part {
	names := make([]any, len(given))
	for i, name := range given {
		if err := form.Name(name, what); err != nil {
			return form.Part{Err: form.In(err, form.Item("name", i))}
		}
		names[i] = name
	}
	return form.Part{Tree: names}
}

// Whole counts a time in the unit of a member. What the unit cannot hold is refused.
func Whole(length, unit time.Duration, units string) form.Part {
	if length < 0 || length%unit != 0 {
		return form.Part{Err: form.Refuse("%s is not a number of whole %s", length, units)}
	}
	return form.Part{Tree: uint64(length / unit)}
}

// Seconds is Whole for a time of at least one second.
func Seconds(length time.Duration) form.Part {
	part := Whole(length, time.Second, "seconds")
	if part.Err == nil && length == 0 {
		part.Err = form.Refuse("the time is at least one second")
	}
	return part
}

// Moment counts the milliseconds since 1970. What is less than one is cut off.
func Moment(moment time.Time) form.Part {
	since := moment.UnixMilli()
	if since < 0 {
		return form.Part{Err: form.Refuse("the time %s is before 1970", moment.UTC().Format(time.RFC3339))}
	}
	return form.Part{Tree: uint64(since)}
}

// Nanoseconds counts the nanoseconds since 1970, which 64 bits hold until 2262.
func Nanoseconds(moment time.Time) form.Part {
	since := moment.Unix()
	if since < 0 || since >= math.MaxInt64/int64(time.Second) {
		return form.Part{Err: form.Refuse("the time %s is not between 1970 and 2262", moment.UTC().Format(time.RFC3339))}
	}
	return form.Part{Tree: uint64(moment.UnixNano())}
}

// ID takes the new id that a program gives to an operation.
func ID(id value.RecordID) form.Part {
	if id == (value.RecordID{}) {
		return form.Part{Err: form.Refuse("the id is empty: value.NewRecordID makes a new one")}
	}
	return form.Part{Tree: id}
}

// Folder takes the path of a folder of functions, `reports/daily`, and gives its names.
func Folder(path string) form.Part {
	if path == "" {
		return form.Part{Err: form.Refuse("a folder has no name")}
	}
	var names []any
	for name := range strings.SplitSeq(path, "/") {
		if err := form.Name(name, "a folder in the path "+tree.Quote(path)); err != nil {
			return form.Part{Err: err}
		}
		names = append(names, name)
	}
	return form.Part{Tree: names}
}

// Positive takes a number that cannot be 0; what says of what it is.
func Positive(number uint64, what string) form.Part {
	if number == 0 {
		return form.Part{Err: form.Refuse("%s is at least 1, not 0", what)}
	}
	return form.Part{Tree: number}
}
