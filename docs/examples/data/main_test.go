// Package data_test has the examples of docs/data. They run in the live job.
package data_test

import (
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/value"
)

func TestMain(m *testing.M) { guide.Main(m) }

type User struct {
	ID    value.RecordID `shamir:"_id"`
	Name  string         `shamir:"name"`
	Email string         `shamir:"email"`
	Age   int            `shamir:"age"`
}

type Order struct {
	Number int    `shamir:"number"`
	User   string `shamir:"user"`
	Total  int    `shamir:"total"`
	State  string `shamir:"state"`
}
