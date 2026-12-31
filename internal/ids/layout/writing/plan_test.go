package writing

import (
	"reflect"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

type ordinaryList []any

type listRecord struct {
	Items ordinaryList `shamir:"items"`
}

type setRecord struct {
	Items tree.SetValue `shamir:"items"`
}

func TestPlannerWritesSetValueLikeNamedSlice(t *testing.T) {
	want := value.Object{{Name: "items", Value: []any{int64(1), "two"}}}
	ordinary := Record(listRecord{Items: ordinaryList{int64(1), "two"}}, Inserted)
	set := Record(setRecord{Items: tree.SetValue{int64(1), "two"}}, Inserted)

	if ordinary.Err != nil || !reflect.DeepEqual(ordinary.Tree, want) {
		t.Fatalf("ordinary named slice: got %#v, %v; want %#v", ordinary.Tree, ordinary.Err, want)
	}
	if set.Err != nil || !reflect.DeepEqual(set.Tree, want) {
		t.Errorf("tree.SetValue: got %#v, %v; want %#v", set.Tree, set.Err, want)
	}
}
