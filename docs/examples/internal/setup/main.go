package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := shamir.Open(ctx, os.Getenv("SHAMIR_SERVER"),
		shamir.Password("admin", os.Getenv("ADMIN_PASSWORD")))
	if err != nil {
		return err
	}
	defer client.Close(ctx)

	// The program gets a user of its own, and below a database that belongs to him. What is there
	// already is left as it is, so this may run again after it has failed half way.
	_, err = client.Do(ctx,
		admin.CreateScramUserRequest("librarian", os.Getenv("LIBRARY_PASSWORD")).Confirm())
	if err != nil && !errors.Is(err, shamir.Code("user_exists")) {
		return err
	}
	users, err := shamir.Fetch[receipt.Users](ctx, client, "default", admin.ListUsers())
	if err != nil {
		return err
	}
	var librarian uint64
	for _, user := range users.Users {
		if user.Name == "librarian" {
			librarian = user.ID
		}
	}

	// A database has repositories, and a repository has tables. The database `default` is
	// there from the beginning.
	if _, err := client.Run(ctx, "default", ddl.CreateDatabase("library").IfNotExists()); err != nil {
		return err
	}
	for _, op := range []query.Operation{
		ddl.CreateRepo("main").IfNotExists(),
		admin.Chown(admin.Repo("library", "main"), librarian).Confirm(),
		admin.Chown(admin.Database("library"), librarian).Confirm(),
	} {
		if _, err := client.Run(ctx, "library", op); err != nil {
			return err
		}
	}
	fmt.Println("the database library belongs to librarian")
	return nil
}
