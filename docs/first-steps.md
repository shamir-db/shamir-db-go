# First steps

At the end of this page a server runs on your computer, and a Go program of yours keeps books
in it. You need Go 1.26 or later. There are no finished programs of the server yet, so you also
need what builds it: Rust with `rustup`, and a C compiler, such as `gcc`, `clang` or the C++ build
tools of Visual Studio.

The commands are for a Unix shell; on Windows use Git Bash.

## 1. The server

Build it from its sources. The third line chooses the version of the server with which this client
is tested. The build takes long; with `CARGO_PROFILE_RELEASE_LTO=false` before the last line it is
shorter, and the server somewhat slower.

```sh
git clone https://github.com/shamir-db/shamir-db
cd shamir-db
git checkout e02c997f18bb60ed7f3ab8679d904ad2fb7ebc32
cargo build --release -p shamir-server
```

Save this as `server.ktav` in the same directory. `/home/me/library-data` stands there three times:
put the full path of a directory of yours in its place, one that is not there yet, on Windows with
forward slashes, such as `C:/library-data`.

```ktav
data_dir: /home/me/library-data

listeners: [
    {
        kind: tcp
        addr: 127.0.0.1:7331
        profile: tls_exporter
    }
]

tls: {
    cert_path: /home/me/library-data/cert.pem
    key_path: /home/me/library-data/key.pem
}

kdf_defaults: {
    memory_kb: 19456
    time: 2
    parallelism: 1
    argon2_version: 19
}

observability: {
    addr: 127.0.0.1:0
}
```

`listeners` is how clients reach the server, `kdf_defaults` how much work a wrong guess of a
password costs, and `observability` where a program that watches the server finds its state; the
port 0 is any free one.

Start it. The first start makes the directory, a key and a certificate, and an administrator
called `admin` with the password that it reads:

```sh
printf '%s\n' 'the first long password' | ./target/release/shamir-server --config server.ktav --bootstrap-password-stdin
```

The server goes on running in this terminal. One line of its log has its **pin**:

```text
server Ed25519 identity SHA-256 pin pin=PIN
```

`PIN` stands for 64 hexadecimal digits. They are the fingerprint of the key of this server. A
client that knows them can not be led to another server, so no certificate authority is needed.
Copy them.

## 2. The program

Open another terminal and begin a module:

```sh
mkdir library && cd library
go mod init library
go get github.com/shamir-db/shamir-db-go
```

There are two programs. The first one is for the administrator and runs once: it makes a user
and a database for the second one. Save it as `setup/main.go`:

```go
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
```

The second one is the program itself, `main.go`:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
)

// schema is what this program needs of its database.
var schema = migrate.NewSet(
	migration.New("books", 1, "the books",
		ddl.CreateTable("books"),
		ddl.CreateIndex("books", "by_title", ddl.Unique(query.Field("title")))),
)

type Book struct {
	Title string `shamir:"title"`
	Year  int    `shamir:"year"`
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := shamir.Open(ctx, os.Getenv("SHAMIR_SERVER"),
		shamir.Password("librarian", os.Getenv("LIBRARY_PASSWORD")))
	if err != nil {
		return err
	}
	defer client.Close(ctx)

	// The first start makes the table and its index, and the next one finds them.
	if _, err := schema.Up(ctx, client, "library"); err != nil {
		return err
	}

	for title, year := range map[string]int{"Walden": 1854, "Emma": 1815, "Ulysses": 1922} {
		_, err := client.Run(ctx, "library", query.Upsert("books",
			map[string]any{"title": title},
			map[string]any{"title": title, "year": year}))
		if err != nil {
			return err
		}
	}

	old, err := shamir.Fetch[[]Book](ctx, client, "library", query.From("books").
		Where(query.Field("year").Lt(1900)).
		OrderBy(query.Field("year").Asc()))
	if err != nil {
		return err
	}
	for _, book := range old {
		fmt.Println(book.Year, book.Title)
	}
	return nil
}
```

## 3. Run it

The address of the server has its pin. Put yours in the place of `PIN`:

```sh
export SHAMIR_SERVER='shamir+tcp://127.0.0.1:7331?pin=PIN'
export ADMIN_PASSWORD='the first long password'
export LIBRARY_PASSWORD='another long password'
go run ./setup
```

```text
the database library belongs to librarian
```

```sh
go run .
```

```text
1815 Emma
1854 Walden
```

Run it once more. `query.Upsert` changes the record with the same title or adds it, and the unique
index lets no second one come, so there are still three books:

```sh
go run .
```

```text
1815 Emma
1854 Walden
```

`Ctrl+C` in the first terminal stops the server, and the data stays. The next start needs no
password, because the administrator is there already:

```sh
./target/release/shamir-server --config server.ktav
```

The program finds everything again:

```sh
go run .
```

```text
1815 Emma
1854 Walden
```

## What you have seen

- `shamir.Open` connects and logs in. One client is enough for a whole program, also with many
  goroutines, and it connects again by itself.
- An operation, such as `query.From` or `ddl.CreateRepo`, is a value. `Client.Run` sends it and
  gives a `shamir.Result`; `shamir.Fetch` does the same and decodes the answer.
- `Confirm` says that an operation which gives rights or destroys something is meant. Without it
  the server refuses.
- The program works as an ordinary user. It owns its database and has no rights in others.

If the login fails with `ErrPinMismatch`, the pin in the address is that of another server: see
[Users and rights](server/users.md#the-pin-of-the-server). Go on with
[Reading and writing](data/read-and-write.md).
