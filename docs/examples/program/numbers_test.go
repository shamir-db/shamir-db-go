package program_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/query"
)

const limits = "../../program/limits.md"

// check proves a number of a page: so many are possible, and one more is refused.
type check func(ctx context.Context, client *shamir.Client, db string, number int) error

// Where the numbers stand in a row: what is usual, or how much there is, and what is possible.
const (
	usual = 1
	most  = 2
)

// numbersOf runs a check for each row of the table under a heading of limits.md, with the number
// that stands in this cell of it. A row without a check is an error, unless why says something.
func numbersOf(t *testing.T, heading string, cell int, checks map[string]check, why map[string]string) {
	t.Helper()
	rows, err := guide.Rows(limits, heading)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		number, _, _ := strings.Cut(strings.ReplaceAll(row[cell], ",", ""), " ")
		n, err := strconv.Atoi(number)
		if err != nil {
			t.Errorf("the row %q has no number", row)
			continue
		}
		one := checks[row[0]]
		if one == nil && why[row[0]] == "" {
			t.Errorf("nobody checks the row %q", row)
		}
		if one == nil {
			continue
		}
		t.Run(row[0], func(t *testing.T) {
			if err := guide.Do(func(ctx context.Context, client *shamir.Client, db string) error {
				return one(ctx, client, db, n)
			}); err != nil {
				t.Error(err)
			}
		})
	}
	if known := len(checks) + len(why); known != len(rows) {
		t.Errorf("the page has %d rows, and this test knows %d", len(rows), known)
	}
}

// bounded wants that n goes through and that one more is refused with this code.
func bounded(n int, code shamir.Code, try func(n int) error) error {
	if err := try(n); err != nil {
		return fmt.Errorf("%d are refused: %w", n, err)
	}
	if err := try(n + 1); !errors.Is(err, code) {
		return fmt.Errorf("%d give %v, want %s", n+1, err, code)
	}
	return nil
}

// notes adds records to the notes: each has its number, and a text of so many bytes.
func notes(ctx context.Context, client *shamir.Client, db string, count, size int) error {
	records := make([]map[string]any, count)
	for i := range records {
		records[i] = map[string]any{"order": i, "text": strings.Repeat("x", size)}
	}
	_, err := client.Run(ctx, db, query.Insert("notes", records...).Returning(query.Field("order")))
	return err
}

func reads(count int) query.Batch {
	batch := query.NewBatch()
	for i := range count {
		batch = batch.Add(fmt.Sprintf("read_%d", i), query.From("notes").Limit(1))
	}
	return batch
}

// turns runs a loop over so many records, with these limits of the batch and of the loop.
func turns(limits ...query.LimitOption) check {
	return func(ctx context.Context, client *shamir.Client, db string, n int) error {
		if err := notes(ctx, client, db, n+1, 1); err != nil {
			return err
		}
		return bounded(n, shamir.ErrValidation, func(n int) error {
			_, err := client.Execute(ctx, db, query.NewBatch().Limits(limits...).
				Add("notes", query.From("notes").Limit(uint64(n)).Select(query.Field("order"))).
				Add("loop", query.ForEach(query.Result("notes").Column(query.Field("order")), "order",
					query.NewBatch().Limits(limits...).Add("nothing", query.From("products").Limit(1)))))
			return err
		})
	}
}

// nested puts so many batches into each other, each with these limits, and an operation into the
// innermost.
func nested(code shamir.Code, limits ...query.LimitOption) check {
	return func(ctx context.Context, client *shamir.Client, db string, n int) error {
		return bounded(n, code, func(n int) error {
			batch := reads(1)
			for range n {
				batch = query.NewBatch().Limits(limits...).Add("inside", query.SubBatch(batch))
			}
			_, err := client.Execute(ctx, db, batch)
			return err
		})
	}
}

func TestLimitsOfABatch(t *testing.T) {
	numbersOf(t, "The limits of a batch", usual, map[string]check{
		"operations in a batch, `query.MaxQueries`": func(ctx context.Context, client *shamir.Client, db string, n int) error {
			return bounded(n, shamir.ErrValidation, func(n int) error {
				_, err := client.Execute(ctx, db, reads(n))
				return err
			})
		},
		"turns of a loop, `query.MaxIterations`": turns(),
		"bytes of the results, `query.MaxResultSize`": func(ctx context.Context, client *shamir.Client, db string, n int) error {
			// Four of them are a mebibyte and a little more.
			if err := notes(ctx, client, db, 4*n, 256<<10); err != nil {
				return err
			}
			return bounded(4*n-1, shamir.ErrResultTooLarge, func(n int) error {
				_, err := client.Run(ctx, db, query.From("notes").Limit(uint64(n)))
				return err
			})
		},
		"batches inside of batches, `query.MaxNestingDepth`": nested("nesting_too_deep"),
	}, map[string]string{
		"time, `query.MaxExecutionTime`": "a query of so many seconds is too long for a test",
	})
}

// What a batch gets at most, when it asks for more than that.
func TestMostThatABatchGets(t *testing.T) {
	numbersOf(t, "The limits of a batch", most, map[string]check{
		"turns of a loop, `query.MaxIterations`":             turns(query.MaxIterations(1_000_000)),
		"batches inside of batches, `query.MaxNestingDepth`": nested(shamir.ErrInvalid, query.MaxNestingDepth(64)), // the client itself refuses the tenth
	}, map[string]string{
		"operations in a batch, `query.MaxQueries`":   "a server as it is delivered takes fewer, see the next test",
		"time, `query.MaxExecutionTime`":              "a query of so many seconds is too long for a test",
		"bytes of the results, `query.MaxResultSize`": "a server as it is delivered takes fewer",
	})
}

// A server as it is delivered takes 100 operations, however many a batch asks for.
func TestOperationsThatABatchAsksFor(t *testing.T) {
	if err := guide.Do(func(ctx context.Context, client *shamir.Client, db string) error {
		return bounded(100, shamir.ErrValidation, func(n int) error {
			_, err := client.Execute(ctx, db, reads(n).Limits(query.MaxQueries(1000)))
			return err
		})
	}); err != nil {
		t.Error(err)
	}
}

func TestLimitsOfAServer(t *testing.T) {
	// own runs a check with a client whose session has nothing else open.
	own := func(one check) check {
		return func(ctx context.Context, _ *shamir.Client, db string, n int) error {
			client, err := guide.Open(ctx)
			if err != nil {
				return err
			}
			defer client.Close(ctx)
			return one(ctx, client, db, n)
		}
	}
	numbersOf(t, "The limits of a server", usual, map[string]check{
		"sessions of one user, which are clients": func(ctx context.Context, client *shamir.Client, db string, n int) error {
			const password = "a long password for many"
			if _, err := client.Do(ctx, admin.CreateScramUserRequest("many", password).Confirm()); err != nil {
				return err
			}
			var opened []*shamir.Client
			defer func() {
				for _, one := range opened {
					_ = one.Close(ctx)
				}
			}()
			var admission *shamir.Error
			if err := bounded(n, shamir.ErrLoginFull, func(n int) error {
				for len(opened) < n {
					one, err := shamir.Open(ctx, guide.Address(), shamir.Password("many", password), shamir.WithPin(guide.Pin()))
					if err != nil {
						errors.As(err, &admission)
						return err
					}
					opened = append(opened, one)
				}
				return nil
			}); err != nil {
				return err
			}
			if admission == nil || !admission.Retryable {
				return fmt.Errorf("session capacity error is not retryable: %v", admission)
			}
			return nil
		},
		"requests of one session in a second": own(func(ctx context.Context, client *shamir.Client, _ string, n int) error {
			// The server lets so many through at once, and as many more in each second. The client
			// waits for a tenth of a second when there are more, so one with less time tells.
			const callers, little = 30, 50 * time.Millisecond
			var answered, late atomic.Int64
			var end error
			var once sync.Once
			var work sync.WaitGroup
			begun := time.Now()
			until, stop := context.WithCancel(ctx)
			defer stop()
			for range callers {
				work.Go(func() {
					for until.Err() == nil {
						soon, cancel := context.WithTimeout(ctx, little)
						err := client.Ping(soon)
						cancel()
						if errors.Is(err, shamir.ErrRateLimited) || err != nil && !errors.Is(err, shamir.ErrCanceled) {
							once.Do(func() { end = err })
							stop()
							return
						}
						if err != nil {
							// On a slow machine its time may be over before the answer.
							late.Add(1)
						} else {
							answered.Add(1)
						}
					}
				})
			}
			work.Wait()
			if !errors.Is(end, shamir.ErrRateLimited) {
				return fmt.Errorf("after %d requests in %v there is %v", answered.Load()+late.Load(), time.Since(begun), end)
			}
			// Hardly more either: a hundredth is for clocks that go differently. Whether the server has
			// taken the late ones nobody knows, so they count for the least and not for the most.
			bound := float64(n) * (1 + time.Since(begun).Seconds()) * 1.01
			if got := answered.Load(); got+late.Load() < int64(n) || float64(got) > bound {
				return fmt.Errorf("%d requests have passed in %v, and %d had no answer in their time", got, time.Since(begun), late.Load())
			}
			// With time enough nobody hears of it.
			var left atomic.Int64
			left.Store(int64(n))
			errs := make([]error, callers)
			for i := range errs {
				work.Go(func() {
					for errs[i] == nil && left.Add(-1) >= 0 {
						errs[i] = client.Ping(ctx)
					}
				})
			}
			work.Wait()
			return errors.Join(errs...)
		}),
		"open cursors of a session": own(func(ctx context.Context, client *shamir.Client, db string, n int) error {
			opened := 0
			return bounded(n, "cursor_limit_exceeded", func(n int) error {
				for ; opened < n; opened++ {
					if _, err := client.Cursor(ctx, db, query.From("orders"), shamir.PageSize(1)); err != nil {
						return err
					}
				}
				return nil
			})
		}),
		"open transactions of a session": own(func(ctx context.Context, client *shamir.Client, db string, n int) error {
			opened := 0
			return bounded(n, shamir.ErrCanceled, func(n int) error {
				for ; opened < n; opened++ {
					// The next one waits for the end of the one before.
					soon, cancel := context.WithTimeout(ctx, 3*time.Second)
					defer cancel()
					if _, err := client.Begin(soon, db); err != nil {
						return err
					}
				}
				return nil
			})
		}),
		"subscriptions of a connection": own(func(ctx context.Context, client *shamir.Client, db string, n int) error {
			subscribe := func() error {
				_, err := client.Subscribe(ctx, db, query.Subscribe(query.Watch("notes")))
				return err
			}
			for i := range n {
				if err := subscribe(); err != nil {
					return fmt.Errorf("the subscription %d: %w", i+1, err)
				}
			}
			var failure *shamir.Error
			if err := subscribe(); !errors.As(err, &failure) || failure.Fault == nil || failure.Outcome != shamir.NotApplied {
				return fmt.Errorf("one more gives %v", err)
			}
			return nil
		}),
		"age of a session, after which the client logs in again": own(func(_ context.Context, client *shamir.Client, _ string, n int) error {
			if left := time.Until(client.Session().Ends).Hours(); math.Abs(left-float64(n)) > 0.1 {
				return fmt.Errorf("a new session has %.2f hours", left)
			}
			return nil
		}),
		"one request or one answer": own(func(ctx context.Context, client *shamir.Client, db string, n int) error {
			// The client sends no larger request itself.
			if frame.MaxAfterLogin != n<<20 {
				return fmt.Errorf("the client sends and takes %d bytes", frame.MaxAfterLogin)
			}
			// Four of them are a mebibyte and a little more, and do not fit into one request.
			for range 2 {
				if err := notes(ctx, client, db, 2*n, 256<<10); err != nil {
					return err
				}
			}
			return bounded(4*n-1, shamir.ErrConnection, func(rows int) error {
				_, err := client.Execute(ctx, db, query.NewBatch().Limits(query.MaxResultSize(uint64(2*n<<20))).
					Add("notes", query.From("notes").Limit(uint64(rows))))
				return err
			})
		}),
	}, nil)
}
