package shamir_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/receipt"
)

func ExampleClient_ChangePassword() {
	var client *shamir.Client // of shamir.Open with the old password
	var old, fresh string     // from the user

	err := client.ChangePassword(context.Background(), old, fresh, shamir.KeepActiveKeys)
	var failure *shamir.Error
	switch {
	case err == nil:
		fmt.Println("the new password is in effect, and every other program of the account needs it")
	case errors.Is(err, shamir.ErrAccessDenied):
		fmt.Println("the old password is wrong")
	case errors.Is(err, shamir.ErrInvalidPassword):
		fmt.Println("the new password is too weak:", err)
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		fmt.Println("try to log in with the new password, then with the old one: this client keeps the old one until SetCredentials")
	default:
		log.Fatal(err)
	}
}

// A program gets a key of its own, so that it needs no password at its next start.
func ExampleClient_EnrollKey() {
	ctx := context.Background()
	const address = "shamir+tcp://db.example.com:7331"
	client, err := shamir.Open(ctx, address,
		shamir.Password("worker", "correct horse battery staple"), shamir.WithPinFile("pins.json"))
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close(ctx)

	signer, seed, err := shamir.GenerateSigner()
	if err != nil {
		log.Fatal(err)
	}
	// Before the key is of any use, so that none is enrolled that is lost.
	if err := os.WriteFile("worker.key", seed, 0o600); err != nil {
		log.Fatal(err)
	}
	clear(seed)
	key, err := client.EnrollKey(ctx, signer, "worker 7")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("the id of the key is", key.ID)

	// The next start, which has the file and the id.
	if seed, err = os.ReadFile("worker.key"); err != nil {
		log.Fatal(err)
	}
	if signer, err = shamir.NewSigner(seed); err != nil {
		log.Fatal(err)
	}
	clear(seed)
	next, err := shamir.Open(ctx, address, shamir.Key("worker", key.ID, signer), shamir.WithPinFile("pins.json"))
	if err != nil {
		log.Fatal(err)
	}
	defer next.Close(ctx)
}

// The login keys of an account, and the end of one that nobody knows.
func ExampleClient_Do_loginKeys() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open, less than five minutes ago
	reply, err := client.Do(ctx, admin.ListAuthKeysRequest())
	if err != nil {
		log.Fatal(err)
	}
	list, err := shamir.Decode[receipt.AuthKeys](reply)
	if err != nil {
		log.Fatal(err)
	}
	for _, key := range list.Keys {
		if key.RevokedAt == nil && key.Label == "the lost laptop" {
			if _, err := client.Do(ctx, admin.RevokeAuthKeyRequest(key.ID)); err != nil {
				log.Fatal(err)
			}
		}
	}
}

// The sessions of the own account, and the end of all of them.
func ExampleClient_Do_sessions() {
	ctx := context.Background()
	var client *shamir.Client // of shamir.Open
	sessions, err := shamir.Fetch[receipt.Activities](ctx, client, "app", admin.ListActivity(admin.Own, admin.Sessions))
	if err != nil {
		log.Fatal(err)
	}
	for _, session := range sessions.Page.Rows {
		fmt.Println(session.Transport, "since", time.Unix(0, int64(session.CreatedAt)), "idle for", time.Duration(session.IdleNanos))
	}
	// The session of this client ends too. Its next request would open another one.
	if _, err := client.Do(ctx, admin.LogoutEverywhereRequest()); err != nil {
		log.Fatal(err)
	}
}

func ExampleClient_WaitBackup() {
	var client *shamir.Client // of shamir.Open, as a superuser
	started, err := shamir.Fetch[receipt.BackupStarted](context.Background(), client, "app", admin.StartBackup("/var/backups"))
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	backup, err := client.WaitBackup(ctx, "app", started.Payload.ID, shamir.WaitEvery(10*time.Second))
	switch {
	case err == nil:
		fmt.Println("the backup is in", backup.Directory)
	case errors.Is(err, shamir.ErrCanceled):
		fmt.Println("it takes longer than an hour, and goes on")
	case errors.Is(err, shamir.ErrJobFailed):
		fmt.Println("there is no backup:", err, backup.LastError)
	default:
		log.Fatal(err)
	}
}
