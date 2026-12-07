package chat_test

// Benchmarks for the cost of Idempotency-Keys and of reading history. They need
// TEST_DATABASE_URL like the other database tests. Run them with
//
//	go test ./internal/chat -run '^$' -bench . -benchtime 2000x
//
// LAMBDA_BENCH_RTT adds that much simulated network round trip to every database round
// trip, through a local TCP proxy (for example 1ms). LAMBDA_BENCH_REQUESTS prefills
// chat_requests with that many records, half of them expired (for example 1000000).
// docs/research/go-backend-correctness-audit.md records results and methodology.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// queryCounter counts the statements pgx sends, including BEGIN and COMMIT.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (*queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// benchFixture is a migrated database whose services use a pool that counts statements and
// optionally goes through a delaying proxy.
type benchFixture struct {
	fixture

	queries *queryCounter
}

func newBenchFixture(b *testing.B) benchFixture {
	b.Helper()

	direct := databasetest.New(b)

	// Spending is not what these measure: let every User spend without limit, with the same
	// statement a real charge runs.
	if _, err := direct.Exec(
		b.Context(),
		`ALTER TABLE credit_usage DROP CONSTRAINT credit_usage_credits_used_check`,
	); err != nil {
		b.Fatal(err)
	}

	config := direct.Config().Copy()
	config.MaxConns = 32

	if n := os.Getenv("LAMBDA_BENCH_MAX_CONNS"); n != "" {
		size, err := strconv.ParseInt(n, 10, 32)
		if err != nil {
			b.Fatal(err)
		}

		config.MaxConns = int32(size)
	}

	if rtt := os.Getenv("LAMBDA_BENCH_RTT"); rtt != "" {
		d, err := time.ParseDuration(rtt)
		if err != nil {
			b.Fatal(err)
		}

		addr := delayProxy(b, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))), d/2)
		host, port, _ := net.SplitHostPort(addr)

		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			b.Fatal(err)
		}

		config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(p)
		config.ConnConfig.Fallbacks = nil
	}

	counter := &queryCounter{}
	config.ConnConfig.Tracer = counter

	pool, err := pgxpool.NewWithConfig(b.Context(), config)
	if err != nil {
		b.Fatal(err)
	}

	b.Cleanup(pool.Close)

	f := fixture{
		pool:     pool,
		users:    user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)),
		credits:  usage.NewService(pool),
		projects: project.NewService(pool),
	}
	f.chats = chat.NewService(pool, f.projects, f.credits)

	if n := os.Getenv("LAMBDA_BENCH_REQUESTS"); n != "" {
		owner := benchUser(b, f)
		if _, err := direct.Exec(
			b.Context(),
			`INSERT INTO chat_requests (user_id, idempotency_key, fingerprint, result, created_at)
			SELECT $1, 'prefill-' || g, sha256(g::text::bytea), '{"Content":"prefilled result"}',
				now() - (g % 48) * interval '1 hour' - interval '1 minute'
			FROM generate_series(1, $2::int) g`,
			owner.ID,
			n,
		); err != nil {
			b.Fatal(err)
		}

		if _, err := direct.Exec(b.Context(), `ANALYZE chat_requests`); err != nil {
			b.Fatal(err)
		}
	}

	return benchFixture{fixture: f, queries: counter}
}

func benchUser(b *testing.B, f fixture) user.User {
	b.Helper()

	u, err := f.users.Provision(b.Context(), "user_"+uuid.NewString())
	if err != nil {
		b.Fatal(err)
	}

	if _, err := f.pool.Exec(b.Context(), `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
		VALUES ($1, now(), -1000000000)`, u.ID); err != nil {
		b.Fatal(err)
	}

	return u
}

func benchStart(b *testing.B, f fixture, u user.User) project.Workspace {
	b.Helper()

	w, err := f.chats.Start(b.Context(), u, "benchmark", "")
	if err != nil {
		b.Fatal(err)
	}

	return w
}

// delayProxy forwards TCP connections to target and holds every chunk for oneWay in each
// direction, so a database round trip takes about 2*oneWay longer. Chunks in one direction
// are delayed one after another, which matches PostgreSQL's request-and-response use.
func delayProxy(b *testing.B, target string, oneWay time.Duration) string {
	b.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}

	var wg sync.WaitGroup

	b.Cleanup(func() {
		_ = listener.Close()

		wg.Wait()
	})

	pipe := func(dst, src net.Conn) {
		defer func() { _ = dst.Close() }()

		buf := make([]byte, 64<<10)

		for {
			n, err := src.Read(buf)
			if n > 0 {
				time.Sleep(oneWay)

				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}

			if err != nil {
				return
			}
		}
	}

	wg.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}

			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}

			wg.Go(func() { pipe(server, client) })
			wg.Go(func() { pipe(client, server) })
		}
	})

	return listener.Addr().String()
}

// latencies records operation durations and reports their percentiles.
type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) time(op func() error) error {
	start := time.Now()
	err := op()
	elapsed := time.Since(start)

	l.mu.Lock()
	l.d = append(l.d, elapsed)
	l.mu.Unlock()

	return err
}

func (l *latencies) report(b *testing.B) {
	b.Helper()

	slices.Sort(l.d)

	for _, p := range []struct {
		name string
		q    float64
	}{{"p50", 0.50}, {"p95", 0.95}, {"p99", 0.99}, {"p99.9", 0.999}} {
		i := min(int(p.q*float64(len(l.d))), len(l.d)-1)
		b.ReportMetric(float64(l.d[i].Microseconds())/1000, p.name+"-ms")
	}
}

// runWorkers runs b.N operations on workers goroutines, op(worker, i) for the i-th
// operation of that worker, and reports latency percentiles, throughput and statements per
// operation.
func (f benchFixture) runWorkers(b *testing.B, workers int, op func(worker, i int) error) {
	b.Helper()

	var (
		l    latencies
		next atomic.Int64
		wg   sync.WaitGroup
		errs = make(chan error, workers)
	)

	before := f.queries.n.Load()

	b.ResetTimer()

	start := time.Now()

	for w := range workers {
		wg.Go(func() {
			for i := 0; ; i++ {
				if next.Add(1) > int64(b.N) {
					return
				}

				if err := l.time(func() error { return op(w, i) }); err != nil {
					errs <- err
					return
				}
			}
		})
	}

	wg.Wait()

	elapsed := time.Since(start)

	b.StopTimer()
	close(errs)

	if err := <-errs; err != nil {
		b.Fatal(err)
	}

	b.ReportMetric(float64(f.queries.n.Load()-before)/float64(b.N), "statements/op")
	b.ReportMetric(float64(b.N)/elapsed.Seconds(), "ops/s")
	l.report(b)
}

// BenchmarkSend compares sends without a key, with a new key each time, and repeats of one
// key, one at a time.
func BenchmarkSend(b *testing.B) {
	for _, mode := range []string{"unkeyed", "keyed", "replayed"} {
		b.Run(mode, func(b *testing.B) {
			f := newBenchFixture(b)
			u := benchUser(b, f.fixture)
			w := benchStart(b, f.fixture, u)

			f.runWorkers(b, 1, func(_, i int) error {
				key := ""

				switch mode {
				case "keyed":
					key = "key-" + strconv.Itoa(i)
				case "replayed":
					key = "the-key"
				}

				_, err := f.chats.Send(b.Context(), u, w.ChatID, "hello", key)

				return err
			})
		})
	}
}

// BenchmarkConcurrentSends runs 16 senders: each its own User, or one User's 16 Chats,
// whose charges take turns on that User's Credit row.
func BenchmarkConcurrentSends(b *testing.B) {
	const workers = 16

	for _, users := range []string{"16 Users", "1 User"} {
		for _, keyed := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/keyed=%v", users, keyed), func(b *testing.B) {
				f := newBenchFixture(b)
				senders := make([]user.User, workers)
				chats := make([]uuid.UUID, workers)
				shared := benchUser(b, f.fixture)

				for i := range workers {
					senders[i] = shared
					if users == "16 Users" {
						senders[i] = benchUser(b, f.fixture)
					}

					chats[i] = benchStart(b, f.fixture, senders[i]).ChatID
				}

				f.runWorkers(b, workers, func(w, i int) error {
					key := ""
					if keyed {
						key = fmt.Sprintf("key-%d-%d", w, i)
					}

					_, err := f.chats.Send(b.Context(), senders[w], chats[w], "hello", key)

					return err
				})
			})
		}
	}
}

// BenchmarkSameKeyContention sends 8 copies of each keyed request at once, as a client
// retrying aggressively would; one runs and the others wait and replay.
func BenchmarkSameKeyContention(b *testing.B) {
	const copies = 8

	f := newBenchFixture(b)
	u := benchUser(b, f.fixture)
	w := benchStart(b, f.fixture, u)

	f.runWorkers(b, 1, func(_, i int) error {
		var wg sync.WaitGroup

		errs := make([]error, copies)
		for c := range copies {
			wg.Go(func() {
				_, errs[c] = f.chats.Send(b.Context(), u, w.ChatID, "hello", "key-"+strconv.Itoa(i))
			})
		}

		wg.Wait()

		return errors.Join(errs...)
	})
}

// BenchmarkMessages reads a Chat's history of 50 Messages.
func BenchmarkMessages(b *testing.B) {
	f := newBenchFixture(b)
	u := benchUser(b, f.fixture)
	w := benchStart(b, f.fixture, u)

	for i := range 49 {
		if _, err := f.chats.Send(b.Context(), u, w.ChatID, "message "+strconv.Itoa(i), ""); err != nil {
			b.Fatal(err)
		}
	}

	f.runWorkers(b, 1, func(int, int) error {
		_, err := f.chats.Messages(b.Context(), u, w.ChatID)
		return err
	})
}

// BenchmarkReadsDuringOneUsersSendBurst reads another User's history while one User sends
// from 8 Chats at once. Those sends take turns on the sender's Credit row, each holding a
// pool connection while it waits; LAMBDA_BENCH_MAX_CONNS sets the pool size (pgxpool's
// default is the larger of 4 and the CPU count).
func BenchmarkReadsDuringOneUsersSendBurst(b *testing.B) {
	const senders = 8

	f := newBenchFixture(b)
	sender, reader := benchUser(b, f.fixture), benchUser(b, f.fixture)
	readChat := benchStart(b, f.fixture, reader).ChatID

	ctx, stop := context.WithCancel(b.Context())

	var wg sync.WaitGroup

	for range senders {
		chatID := benchStart(b, f.fixture, sender).ChatID

		wg.Go(func() {
			for ctx.Err() == nil {
				_, _ = f.chats.Send(ctx, sender, chatID, "burst", "")
			}
		})
	}

	b.Cleanup(func() {
		stop()
		wg.Wait()
	})

	f.runWorkers(b, 1, func(int, int) error {
		_, err := f.chats.Messages(b.Context(), reader, readChat)
		return err
	})
}

// BenchmarkRoundTrip measures one SELECT 1, the cost of a database round trip through the
// proxy if LAMBDA_BENCH_RTT is set.
func BenchmarkRoundTrip(b *testing.B) {
	f := newBenchFixture(b)

	f.runWorkers(b, 1, func(int, int) error {
		_, err := f.pool.Exec(b.Context(), `SELECT 1`)
		return err
	})
}
