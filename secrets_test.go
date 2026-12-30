package shamir

import (
	"context"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// Of the two passwords the client keeps only what the next login needs.
func TestPasswordsAreCleared(t *testing.T) {
	const old, fresh = peer.Password, "another long passphrase"
	server := peer.NewServer(t)
	server.Handle = peer.Numeric(func(a *peer.Asked) (any, error) {
		const challenge, changed = 9, uint64(21)
		if a.Kind == challenge {
			nonce, _ := peer.Member(a.Members, 0).([]byte)
			return a.PasswordChallenge(nonce), nil
		}
		if !a.ChangePassword(a.Members) {
			t.Error("the server does not accept the change")
		}
		return nil, a.Last(changed)
	})
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience/2)
	defer cancel()
	open := func(with Credentials) *Client {
		t.Helper()
		c, err := Open(ctx, l.Endpoint.String(), with, WithPin(Pin(server.Pin())))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// awaited are the new passwords that nobody has adopted, and that are still there.
	awaited := func(c *Client) (left int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, a := range c.awaited {
			if !a.next.settled {
				left++
			}
		}
		return left
	}

	c := open(Password(peer.Account, old))
	before := c.with.(link.Password).Secret
	if err := c.ChangePassword(ctx, old, fresh, KeepActiveKeys); err != nil {
		t.Fatal(err)
	}
	after := c.with.(link.Password).Secret
	if before.Len() != 0 || string(after.Bytes()) != fresh || awaited(c) != 0 {
		t.Errorf("the client has %d bytes of the old password and %d of the new one, and awaits %d", before.Len(), after.Len(), awaited(c))
	}
	if err := c.SetCredentials(Key(peer.Account, peer.KeyID, server.Signer())); err != nil {
		t.Fatal(err)
	}
	if after.Len() != 0 {
		t.Errorf("with a key the client has %d bytes of the password", after.Len())
	}
	// With a key that stays in use nobody needs the new one.
	if err := c.ChangePassword(ctx, fresh, old, KeepActiveKeys); err != nil {
		t.Fatal(err)
	}
	if _, isKey := c.with.(link.Key); !isKey || awaited(c) != 0 || len(c.awaited) == 0 || c.awaited[len(c.awaited)-1].next.with.Secret.Len() != 0 {
		t.Errorf("the client logs in with %T and awaits %d", c.with, awaited(c))
	}
	if err := c.Close(ctx); err != nil {
		t.Error(err)
	}

	c = open(Password(peer.Account, old))
	before = c.with.(link.Password).Secret
	if err := c.Close(ctx); err != nil || before.Len() != 0 {
		t.Errorf("after Close the client has %d bytes of the password, %v", before.Len(), err)
	}
}
