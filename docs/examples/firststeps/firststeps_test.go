// Package firststeps_test goes the way of docs/first-steps.md, from its top to its bottom.
package firststeps_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
)

const (
	root   = "../../.."
	page   = "../../first-steps.md"
	module = "github.com/shamir-db/shamir-db-go"
)

func TestMain(m *testing.M) { livetest.Main(m) }

// ofTheServer are the commands that get and build the server. The live job has done the same
// before this test, in its own words, which are compared here.
var ofTheServer = map[string]string{
	"git clone https://github.com/shamir-db/shamir-db": "repository: shamir-db/shamir-db\n",
	"cd shamir-db":                           "working-directory: server-source\n",
	"cargo build --release -p shamir-server": "cargo build --release --locked -p shamir-server\n",
}

// The page starts the server twice. Where the program lies, the live job says too.
const (
	again   = "./target/release/shamir-server --config server.ktav"
	program = `cp "target/release/$PROGRAM"`
)

var start = regexp.MustCompile(`^printf '%s\\n' '([^']+)' \| ` + regexp.QuoteMeta(again) + ` --bootstrap-password-stdin$`)

// reader does what the page tells its reader to do.
type reader struct {
	t *testing.T
	// workflow is the text of the live job.
	workflow string
	// config is what the page has for the server, pin that of its first start.
	config, pin string
	server      *livetest.Server
	// library is the directory of the module.
	library     string
	environment []string
	// printed is the output of the last program, and ran has how often each was run.
	printed string
	ran     map[string]int
}

func TestFirstSteps(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(text), "\n")
	blocks, err := guide.Blocks(page)
	if err != nil {
		t.Fatal(err)
	}
	r := &reader{t: t, workflow: string(workflow), ran: map[string]int{}}
	// files are the sources in the order of the page.
	files := []string{"setup/main.go", "main.go"}
	for _, block := range blocks {
		switch block.Language {
		case "go":
			// The other test compares them with sources that the compiler reads.
			if len(files) == 0 || !strings.Contains(lines[block.Line-3], "`"+files[0]+"`") {
				t.Fatalf("%s:%d: the text before the program does not name its file, one of %q", page, block.Line, files)
			}
			r.save(files[0], block.Text)
			files = files[1:]
		case "ktav":
			r.config = block.Text
		case "text":
			if strings.Contains(block.Text, "PIN") {
				if line := strings.TrimSpace(r.inPlace(block.Text)); !r.server.Log().Has(line) {
					t.Errorf("%s:%d: the log of the server has no line with %q", page, block.Line, line)
				}
			} else if r.printed != block.Text {
				t.Errorf("%s:%d: the program prints %q", page, block.Line, r.printed)
			}
		case "sh":
			for line := range strings.Lines(block.Text) {
				if !r.do(strings.TrimSpace(line)) {
					t.Fatalf("%s:%d: nobody checks the command %q", page, block.Line, line)
				}
			}
		default:
			t.Fatalf("%s:%d: nobody checks a block of the language %q", page, block.Line, block.Language)
		}
	}
	if len(files) > 0 || r.ran["go run ./setup"] != 1 || r.ran["go run ."] != 3 {
		t.Errorf("the page has run %v, and has no program for %q", r.ran, files)
	}
	// It says that this one may run again.
	r.printed = ""
	if r.do("go run ./setup"); r.printed == "" {
		t.Error("setup does not run a second time")
	}
}

// do does a command of the page, and reports whether it knows it.
func (r *reader) do(line string) bool {
	r.t.Helper()
	first := start.FindStringSubmatch(line)
	value, isExport := strings.CutPrefix(line, "export ")
	commit, isCheckout := strings.CutPrefix(line, "git checkout ")
	switch {
	case ofTheServer[line] != "":
		if !strings.Contains(r.workflow, ofTheServer[line]) {
			r.t.Errorf("the live job does not do %q: it has no %q", line, ofTheServer[line])
		}
	case isCheckout:
		if want := tested(r.t); commit != want {
			r.t.Errorf("the page builds the server of the commit %s, and the contract is that of %s: change the line in %s", commit, want, page)
		}
	case first != nil:
		if !strings.Contains(r.workflow, program) {
			r.t.Errorf("the live job finds the server somewhere else: it has no %q", program)
		}
		r.start(first[1])
	case line == again:
		r.startAgain()
	case line == "mkdir library && cd library":
		r.library = filepath.Join(r.t.TempDir(), "library")
		if err := os.Mkdir(r.library, 0o700); err != nil {
			r.t.Fatal(err)
		}
	case line == "go get "+module:
		// The reader gets what is released, and this test what is to be released.
		here, err := filepath.Abs(root)
		if err != nil {
			r.t.Fatal(err)
		}
		r.golang("mod", "edit", "-require="+module+"@v0.0.0", "-replace="+module+"="+filepath.ToSlash(here))
		sums, err := os.ReadFile(filepath.Join(root, "go.sum"))
		if err != nil {
			r.t.Fatal(err)
		}
		r.save("go.sum", string(sums))
	case strings.HasPrefix(line, "go "):
		r.printed = r.golang(strings.Fields(line)[1:]...)
		r.ran[line]++
	case isExport:
		r.environment = append(r.environment, strings.ReplaceAll(value, "'", ""))
	default:
		return false
	}
	return true
}

// tested is the commit of the server that the live job builds.
func tested(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, "testdata", "contract", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Commit string `json:"source_commit"`
	}
	if err := json.Unmarshal(text, &manifest); err != nil || manifest.Commit == "" {
		t.Fatalf("the manifest of the contract names no commit: %v", err)
	}
	return manifest.Commit
}

// save writes a file of the module.
func (r *reader) save(name, text string) {
	r.t.Helper()
	path := filepath.Join(r.library, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// golang runs the go command in the module, and gives what it prints.
func (r *reader) golang(arguments ...string) string {
	r.t.Helper()
	command := exec.Command("go", arguments...)
	command.Dir = r.library
	// The requirements of the client come into go.mod by themselves, as after go get.
	command.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	for _, variable := range r.environment {
		command.Env = append(command.Env, r.inPlace(variable))
	}
	var failure bytes.Buffer
	command.Stderr = &failure
	printed, err := command.Output()
	if err != nil {
		r.t.Fatalf("go %q: %v\n%s%s", arguments, err, printed, failure.String())
	}
	return string(printed)
}

// inPlace puts what is only known here in the place of what the page has for it. The port is
// another one after each start.
func (r *reader) inPlace(text string) string {
	return strings.NewReplacer("127.0.0.1:7331", r.server.Endpoints()["tls"].Authority(), "PIN", r.pin).Replace(text)
}

// start starts the server with the configuration of the page, in a directory and on a port that
// nobody else has.
func (r *reader) start(password string) {
	r.t.Helper()
	r.server = livetest.Own(r.t, livetest.Config{
		Text: func(dir, _ string) string {
			return strings.NewReplacer("/home/me/library-data", dir+"/library-data", "127.0.0.1:7331", "127.0.0.1:0").Replace(r.config)
		},
		Listeners: 1,
		Password:  password,
	})
	r.pin = r.server.Pin()
}

// startAgain is Ctrl+C and the second start.
func (r *reader) startAgain() {
	r.t.Helper()
	if err := r.server.Interrupt(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.server.WaitExit(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.server.Run(); err != nil {
		r.t.Fatal(err)
	}
	livetest.ShowLog(r.t, r.server)
}
