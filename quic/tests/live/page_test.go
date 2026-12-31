package live_test

import (
	"context"
	"testing"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/quic"
)

// ping is what README.md of the repository shows of this module. TestPages of the main module
// compares the two.
func ping(ctx context.Context, address, password string, pin shamir.Pin) error {
	client, err := shamir.Open(ctx, address,
		shamir.Password("admin", password), shamir.WithPin(pin), quic.Transport())
	if err != nil {
		return err
	}
	defer client.Close(ctx)
	return client.Ping(ctx)
}

func TestWhatThePageShows(t *testing.T) {
	s := theServer(t)
	pin, err := shamir.ParsePin(s.Pin())
	if err != nil {
		t.Fatal(err)
	}
	if err := ping(patient(t), endpoint(s).String(), livetest.Password, pin); err != nil {
		t.Error(err)
	}
}
