// Package program_test has the examples of docs/program. They run in the live job.
package program_test

import (
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
)

func TestMain(m *testing.M) { guide.Main(m) }

type Order struct {
	Number int    `shamir:"number" json:"number"`
	User   string `shamir:"user" json:"user"`
	Total  int    `shamir:"total" json:"total"`
	State  string `shamir:"state" json:"state"`
}
