// Package live_test runs against a real shamir-server. SHAMIR_SERVER_BIN names the
// program; without it the tests are skipped, and with SHAMIR_LIVE_REQUIRED set
// they fail instead.
package live_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

const (
	superuser     = livetest.Superuser
	adminPassword = livetest.Password

	// patience bounds every wait of a test.
	patience = livetest.Patience
)

func TestMain(m *testing.M) { livetest.Main(m) }

// theServer is the server of all tests that do not stop it.
func theServer(t *testing.T) *livetest.Server {
	t.Helper()
	return livetest.Shared(t, livetest.Standard)
}

// relay passes bytes to the server and back until it is cut.
type relay struct {
	endpoint address.Endpoint
	listener net.Listener
	work     sync.WaitGroup

	mu   sync.Mutex
	open []net.Conn
	live atomic.Int64

	gateMu       sync.Mutex
	gate         chan struct{}
	gateHit      chan struct{}
	gateResponse bool
}

func newRelay(t *testing.T, to address.Endpoint) *relay {
	t.Helper()
	r := &relay{}
	var err error
	dial := func() (net.Conn, error) { return net.Dial("tcp", to.DialAddress()) }
	if to.Kind() == address.Local {
		path := ""
		r.listener, path = peer.ListenLocal(t)
		r.endpoint, err = address.NewLocal(path)
		dial = func() (net.Conn, error) { return peer.DialLocal(to.Path()) }
	} else if r.listener, err = net.Listen("tcp", "127.0.0.1:0"); err == nil {
		r.endpoint, err = address.New(to.Kind(), "127.0.0.1", uint16(r.listener.Addr().(*net.TCPAddr).Port))
	}
	if err != nil {
		t.Fatal(err)
	}
	r.work.Go(func() {
		for {
			client, err := r.listener.Accept()
			if err != nil {
				return
			}
			server, err := dial()
			if err != nil {
				_ = client.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, client, server)
			r.live.Add(1)
			r.mu.Unlock()
			var remaining atomic.Int32
			remaining.Store(2)
			for i, way := range [][2]net.Conn{{client, server}, {server, client}} {
				way := way
				responseTraffic := i == 0
				r.work.Go(func() {
					reader := gatedRelayReader{relay: r, source: way[1], response: responseTraffic}
					_, _ = io.Copy(way[0], reader)
					_ = way[0].Close()
					if remaining.Add(-1) == 0 {
						r.live.Add(-1)
					}
				})
			}
		}
	})
	t.Cleanup(func() {
		_ = r.listener.Close()
		r.cut()
		waitForGroup(t, "relay", &r.work, patience)
	})
	return r
}

// gatedRelayReader pauses bytes in the selected direction at the relay.
type gatedRelayReader struct {
	relay    *relay
	source   net.Conn
	response bool
}

func (r gatedRelayReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	if n == 0 {
		return n, err
	}
	r.relay.gateMu.Lock()
	gate, hit := r.relay.gate, r.relay.gateHit
	if r.relay.gateResponse != r.response {
		gate, hit = nil, nil
	}
	r.relay.gateMu.Unlock()
	if gate != nil {
		select {
		case hit <- struct{}{}:
		default:
		}
		<-gate
	}
	return n, err
}

// holdTraffic gates request bytes on the relay until release is called, and reports when
// actual client traffic reaches the gate.
func (r *relay) holdTraffic() (<-chan struct{}, func()) {
	return r.holdDirection(false)
}

// holdResponses gates server-to-client bytes until release is called.
func (r *relay) holdResponses() (<-chan struct{}, func()) {
	return r.holdDirection(true)
}

func (r *relay) holdDirection(response bool) (<-chan struct{}, func()) {
	gate, hit := make(chan struct{}), make(chan struct{}, 1)
	r.gateMu.Lock()
	r.gate, r.gateHit, r.gateResponse = gate, hit, response
	r.gateMu.Unlock()
	return hit, func() {
		r.gateMu.Lock()
		if r.gate == gate {
			r.gate, r.gateHit = nil, nil
		}
		r.gateMu.Unlock()
		close(gate)
	}
}

// cut closes every connection and reports how many connections it cut.
func (r *relay) cut() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	cut := int(r.live.Load())
	for _, conn := range r.open {
		_ = conn.Close()
	}
	r.open = nil
	return cut
}

// connections counts the connections opened since the last cut.
func (r *relay) connections() int {
	return int(r.live.Load())
}

func waitForRelayDrain(t testing.TB, r *relay) bool {
	t.Helper()
	timer := time.NewTimer(patience)
	defer timer.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for r.connections() != 0 {
		select {
		case <-timer.C:
			t.Errorf("relay connections did not close within %v", patience)
			return false
		case <-ticker.C:
		}
	}
	return true
}

func waitForGroup(t testing.TB, what string, group *sync.WaitGroup, limit time.Duration) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		t.Errorf("%s did not finish within %v", what, limit)
		return false
	}
}

func clientGoroutineStacks() map[string]int {
	const module = "github.com/shamir-db/shamir-db-go/internal/"
	all := make([]byte, 4<<20)
	stacks := string(all[:runtime.Stack(all, true)])
	got := make(map[string]int)
	for stack := range strings.SplitSeq(stacks, "\n\n") {
		if !strings.Contains(stack, module) || strings.Contains(stack, "/tests/") {
			continue
		}
		if _, frames, ok := strings.Cut(stack, "\n"); ok {
			got[frames]++
		}
	}
	return got
}

func wantNoClientGoroutines(t testing.TB, baseline map[string]int) {
	t.Helper()
	deadline := time.NewTimer(patience)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		current := clientGoroutineStacks()
		var left []string
		for stack, count := range current {
			if count > baseline[stack] {
				left = append(left, stack)
			}
		}
		if len(left) == 0 {
			return
		}
		select {
		case <-deadline.C:
			t.Errorf("goroutines of this test's client are left:\n%s", strings.Join(left, "\n\n"))
			return
		case <-ticker.C:
		}
	}
}

const replicationPassword = "replication test password"

func replicationClient(t *testing.T, owner *shamir.Client, name string) *shamir.Client {
	t.Helper()
	if _, err := owner.Do(patient(t), admin.CreateScramUserRequest(name, replicationPassword).Confirm()); err != nil {
		t.Fatalf("create replicator %q: %v", name, err)
	}
	if _, err := owner.Do(patient(t), admin.GrantReplicatorRequest(name).Confirm()); err != nil {
		t.Fatalf("grant replicator %q: %v", name, err)
	}
	return openClient(t, "tls", name, replicationPassword)
}

func allowReplicationRead(t *testing.T, owner *shamir.Client, db string, tables ...string) {
	t.Helper()
	for _, resource := range []admin.Resource{admin.Database(db), admin.Repo(db, "main")} {
		mustRun(t, owner, db, admin.Chmod(resource, 0o777).Confirm())
	}
	for _, table := range tables {
		mustRun(t, owner, db, admin.Chmod(admin.Table(db, "main", table), 0o777).Confirm())
	}
}

// A replicator can discover a repository and pull its journal from one server.
func TestReplicationHelloAndPullAsReplicator(t *testing.T) {
	owner := openAdmin(t)
	db := newDatabase(t, owner, "items")
	mustRun(t, owner, db, query.Insert("items", map[string]any{"name": "first"}))
	allowReplicationRead(t, owner, db, "items")
	replicator := replicationClient(t, owner, db+"_replicator")

	helloReply, err := replicator.Do(patient(t), admin.ReplHelloRequest("go-live-node", "identity_fence"))
	if err != nil {
		t.Fatal(err)
	}
	hello, err := shamir.Decode[receipt.ReplHello](helloReply)
	if err != nil {
		t.Fatal(err)
	}
	if hello.Variant != "hello" {
		t.Fatalf("hello variant is %q", hello.Variant)
	}
	found := false
	for _, repo := range hello.Repos {
		if repo.Database == db && repo.Repo == "main" {
			found = true
			if repo.CurrentVersion == 0 {
				t.Errorf("the advertised repository has no committed version: %+v", repo)
			}
		}
	}
	if !found {
		t.Fatalf("hello does not advertise %s/main: %+v", db, hello.Repos)
	}

	pullReply, err := replicator.Do(patient(t), admin.ReplPullRequest(
		db, "main", 0, 100,
		admin.WaitForChanges(patience), admin.Capabilities("identity_fence"),
	))
	if err != nil {
		t.Fatal(err)
	}
	pull, err := shamir.Decode[receipt.ReplPull](pullReply)
	if err != nil {
		t.Fatal(err)
	}
	// One byte is an empty list.
	if pull.Variant != "pull" || pull.CurrentVersion == 0 || len(pull.Events) <= 1 || pull.GapAt != nil {
		t.Errorf("pull is %+v; want events, a positive version, and no gap", pull)
	}
}

func replicationServerConfig(base livetest.Config, user, password string) livetest.Config {
	text := base.Text
	base.Text = func(dir, local string) string {
		return text(dir, local) + fmt.Sprintf(`
replication: {
    replicator_user: %s
    replicator_password: %s
    server_name: localhost
}
`, user, password)
	}
	return base
}

// A publication on the shared server backs a subscription on an owned server.
func TestPublicationProfileAndPausedSubscriptionLifecycle(t *testing.T) {
	upstream := openAdmin(t)
	sourceDB := newDatabase(t, upstream, "items")
	publication, profile := sourceDB+"_publication", sourceDB+"_profile"
	mustRun(t, upstream, sourceDB, admin.CreatePublication(publication, admin.WholeRepo(sourceDB, "main")))
	allowReplicationRead(t, upstream, sourceDB, "items")
	replicatorName := sourceDB + "_replicator"
	replicationClient(t, upstream, replicatorName)

	follower := livetest.Own(t, replicationServerConfig(livetest.Standard, replicatorName, replicationPassword))
	client := openClientOf(t, follower, new(pinMemory), "tls", superuser, adminPassword)
	if _, err := client.Run(patient(t), "default", ddl.CreateDatabase(sourceDB)); err != nil {
		t.Fatal(err)
	}
	newRepo(t, client, sourceDB, "main", "items")
	db, subscription := sourceDB, sourceDB+"_subscription"
	publications := fetch[receipt.Publications](t, upstream, sourceDB, admin.ListPublications())
	foundPublication := false
	for _, item := range publications.Publications {
		if item.Name == publication {
			foundPublication = len(item.Scopes) == 1 && item.Scopes[0].Database == sourceDB && item.Scopes[0].Repo == "main"
		}
	}
	if !foundPublication {
		t.Fatalf("publication %q is missing or has the wrong scope: %+v", publication, publications.Publications)
	}
	mustRun(t, client, db, admin.CreateReplicationProfile(profile, admin.StreamOf(admin.WholeRepo(db, "main"))))
	mustRun(t, client, db, admin.CreateSubscription(subscription, admin.Subscription{
		Upstream: "tls://" + theServer(t).Endpoints()["tls"].DialAddress(), Publication: publication, Profile: profile,
	}))

	listed := fetch[receipt.Subscriptions](t, client, db, admin.ListSubscriptions())
	foundSubscription := false
	for _, item := range listed.Subscriptions {
		if item.Name == subscription {
			foundSubscription = true
			if item.Publication != publication || item.Profile != profile || item.State != "active" {
				t.Errorf("subscription is %+v; want its publication, profile, and active state", item)
			}
		}
	}
	if !foundSubscription {
		t.Fatalf("subscription %q is not listed: %+v", subscription, listed.Subscriptions)
	}

	written := mustRun(t, upstream, sourceDB, query.Insert("items", map[string]any{"name": "from-upstream"}))
	if written.Transaction == nil || written.Transaction.CommitVersion == 0 {
		t.Fatalf("upstream insert has no committed version: %+v", written.Transaction)
	}
	if _, err := client.WaitReplica(patient(t), db, "main", written.Transaction.CommitVersion, often); err != nil {
		t.Fatalf("wait for replicated version %d: %v", written.Transaction.CommitVersion, err)
	}
	// The server of this contract names the version a moment before its rows can be read; its
	// next version does not (shamir-db #2878).
	rows, err := shamir.Wait(patient(t), func(context.Context) (*shamir.Result, bool, error) {
		rows := mustRun(t, client, db, query.From("items"))
		return rows, len(rows.Rows) > 0, nil
	}, often)
	if err != nil || len(rows.Rows) != 1 || rows.Rows[0].Fields["name"] != "from-upstream" {
		t.Fatalf("follower rows are %+v, %v; want the upstream row", rows, err)
	}

	mustRun(t, client, db, admin.PauseSubscription(subscription))
	listed = fetch[receipt.Subscriptions](t, client, db, admin.ListSubscriptions())
	foundSubscription = false
	for _, item := range listed.Subscriptions {
		if item.Name == subscription {
			foundSubscription = true
			if item.State != "paused" {
				t.Errorf("paused subscription is %+v", item)
			}
		}
	}
	if !foundSubscription {
		t.Errorf("paused subscription %q is missing from %+v", subscription, listed.Subscriptions)
	}
	mustRun(t, client, db, admin.DropSubscription(subscription).Confirm())
	mustRun(t, client, db, admin.DropReplicationProfile(profile).Confirm())
	mustRun(t, upstream, sourceDB, admin.DropPublication(publication).Confirm())
	listed = fetch[receipt.Subscriptions](t, client, db, admin.ListSubscriptions())
	for _, item := range listed.Subscriptions {
		if item.Name == subscription {
			t.Errorf("dropped subscription remains listed: %+v", item)
		}
	}
	publications = fetch[receipt.Publications](t, upstream, sourceDB, admin.ListPublications())
	for _, item := range publications.Publications {
		if item.Name == publication {
			t.Errorf("dropped publication remains listed: %+v", item)
		}
	}
}

// A follower's first pull creates a hold that an administrator can list and cancel.
func TestJournalHoldIsListedAndCancelled(t *testing.T) {
	owner := openAdmin(t)
	db := newDatabase(t, owner, "items")
	mustRun(t, owner, db, query.Insert("items", map[string]any{"name": "first"}))
	allowReplicationRead(t, owner, db, "items")
	replicator := replicationClient(t, owner, db+"_replicator")
	const follower = "0123456789abcdef"

	answer, err := replicator.Do(patient(t), admin.ReplPullRequest(
		db, "main", 0, 100,
		admin.WaitForChanges(patience), admin.Capabilities("identity_fence", "follower:"+follower+"@go-live-node"),
	))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shamir.Decode[receipt.ReplPull](answer); err != nil {
		t.Fatal(err)
	}

	holds := fetch[receipt.JournalHolds](t, owner, db, admin.ListJournalHolds("main"))
	if holds.Repo != "main" || len(holds.Holds) != 1 {
		t.Fatalf("journal holds are %+v", holds)
	}
	hold := holds.Holds[0]
	if hold.ID == "" || hold.Account != db+"_replicator" || hold.FollowerID != follower || hold.NodeID != "go-live-node" {
		t.Fatalf("journal hold is %+v", hold)
	}
	mustRun(t, owner, db, admin.CancelJournalHold("main", hold.ID))
	holds = fetch[receipt.JournalHolds](t, owner, db, admin.ListJournalHolds("main"))
	if len(holds.Holds) != 0 {
		t.Errorf("holds after cancellation are %+v", holds.Holds)
	}
}
