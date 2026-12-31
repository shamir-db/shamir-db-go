// Package server_test has the examples of docs/server. They run in the live job.
package server_test

import (
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
)

func TestMain(m *testing.M) { guide.Main(m) }

type Order struct {
	Number int    `shamir:"number"`
	User   string `shamir:"user"`
	Total  int    `shamir:"total"`
	State  string `shamir:"state"`
}
