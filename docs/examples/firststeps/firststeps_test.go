// Package firststeps_test goes the way of docs/first-steps.md, from its top to its bottom.
package firststeps_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
)

const page = "../../first-steps.md"

// programs are the sources of the page, by the commands that run them there.
var programs = map[string]string{
	"go run ./setup": "../internal/setup",
	"go run .":       "../internal/library",
}

// before are the commands that a reader needs and this test does not: the server program is
// here already, and so is the module.
var before = []string{
	"git clone https://github.com/shamir-db/shamir-db",
	"cd shamir-db",
	"cargo build --release -p shamir-server",
	"mkdir library && cd library",
	"go mod init library",
	"go get github.com/shamir-db/shamir-db-go",
}

// start is how the page starts the server, which is how livetest does it too.
var start = regexp.MustCompile(`^printf '%s\\n' '([^']+)' \| \./target/release/shamir-server --config server\.ktav --bootstrap-password-stdin$`)

func TestFirstSteps(t *testing.T) {
	program, err := livetest.Program()
	if err != nil {
		t.Fatal(err)
	}
	if program == "" {
		t.Skipf("no live test: %s", livetest.Missing)
	}
	blocks, err := guide.Blocks(page)
	if err != nil {
		t.Fatal(err)
	}
	built := map[string]string{}
	for command, source := range programs {
		built[command] = filepath.Join(t.TempDir(), "program.exe")
		if printed, err := exec.Command("go", "build", "-o", built[command], source).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, printed)
		}
	}

	var server *livetest.Server
	var config, printed string
	var environment []string
	ran := map[string]int{}
	// inPlace puts what is only known here in the place of what the page has for it.
	inPlace := func(text string) string {
		return strings.NewReplacer("127.0.0.1:7331", server.Endpoints()["tls"].Authority(), "PIN", server.Pin()).Replace(text)
	}
	for _, block := range blocks {
		at := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("%s:%d: "+format, append([]any{page, block.Line}, args...)...)
		}
		switch block.Language {
		case "go":
			// The other test compares it with the sources of the programs.
			continue
		case "ktav":
			config = block.Text
			continue
		case "text":
			if strings.Contains(block.Text, "PIN") {
				if line := strings.TrimSpace(inPlace(block.Text)); !server.Log().Has(line) {
					at("the log of the server has no line with %q", line)
				}
			} else if printed != block.Text {
				at("the program prints %q", printed)
			}
			continue
		case "sh":
		default:
			at("nobody checks a block of the language %q", block.Language)
		}
		for line := range strings.Lines(block.Text) {
			line = strings.TrimSpace(line)
			starts := start.FindStringSubmatch(line)
			value, isExport := strings.CutPrefix(line, "export ")
			switch {
			case slices.Contains(before, line):
			case starts != nil:
				server = run(t, program, config, starts[1])
			case isExport:
				environment = append(environment, strings.ReplaceAll(inPlace(value), "'", ""))
			case built[line] != "":
				command := exec.Command(built[line])
				command.Env = append(os.Environ(), environment...)
				output, err := command.CombinedOutput()
				if err != nil {
					at("%s: %v\n%s", line, err, output)
				}
				printed = string(output)
				ran[line]++
			default:
				at("nobody checks the command %q", line)
			}
		}
	}
	for command := range programs {
		if ran[command] == 0 {
			t.Errorf("the page does not run %q", command)
		}
	}
}

// run starts the server with the configuration of the page, in a directory and on ports that
// nobody else has.
func run(t *testing.T, program, config, password string) *livetest.Server {
	t.Helper()
	server, err := livetest.Start(program, livetest.Config{
		Text: func(dir, _ string) string {
			own := strings.NewReplacer("/tmp/library", dir+"/library", ":7331", ":0").Replace(config)
			return own + "\nobservability: {\n    addr: 127.0.0.1:0\n}\n"
		},
		Listeners: 1,
		Password:  password,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the server:\n%s", server.Log().Tail())
		}
	})
	return server
}
