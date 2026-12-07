package usage_test

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func charge(tb testing.TB, pool *pgxpool.Pool, credits *usage.Service, u user.User) error {
	tb.Helper()

	return pgx.BeginFunc(tb.Context(), pool, func(tx pgx.Tx) error { return credits.ChargeTx(tb.Context(), tx, u) })
}

func newUser(t *testing.T, pool *pgxpool.Pool, plan user.Plan) user.User {
	t.Helper()

	u, err := user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)).
		Provision(t.Context(), "user_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	u.Plan = plan

	return u
}

func setUsage(t *testing.T, pool *pgxpool.Pool, u user.User, used int, startedAgo time.Duration) {
	t.Helper()

	if _, err := pool.Exec(t.Context(), `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
		VALUES ($1, now() - $2::interval, $3)
		ON CONFLICT (user_id) DO UPDATE SET window_started_at = excluded.window_started_at, credits_used = excluded.credits_used`,
		u.ID, startedAgo, used); err != nil {
		t.Fatal(err)
	}
}

func TestChargeSpendsOneCreditAtATimeUntilTheAllowanceRunsOut(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)

	for i := range 10 {
		if err := charge(t, pool, credits, u); err != nil {
			t.Fatalf("charge %d: %v", i+1, err)
		}
	}

	if err := charge(t, pool, credits, u); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Fatalf("11th charge: %v, want ErrCreditsExhausted", err)
	}

	status, err := credits.Status(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}

	if status.Remaining != 0 || status.WindowEndsAt == nil {
		t.Fatalf("Status %+v, want an active window with nothing left", status)
	}
}

func TestChargeStartsANewWindowOnceTheOldOneElapses(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	setUsage(t, pool, u, 10, 30*24*time.Hour+time.Minute)

	if err := charge(t, pool, credits, u); err != nil {
		t.Fatalf("charge after the window elapsed: %v", err)
	}

	status, err := credits.Status(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}

	if status.Remaining != 9 || status.WindowEndsAt == nil || time.Until(*status.WindowEndsAt) < 29*24*time.Hour {
		t.Fatalf("Status %+v, want a new window with 9 left", status)
	}
}

func TestChargeRejectsAUserWhosePlanShrankBelowTheirSpending(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	setUsage(t, pool, u, 40, time.Hour)

	if err := charge(t, pool, credits, u); !errors.Is(err, usage.ErrCreditsExhausted) {
		t.Fatalf("charge: %v, want ErrCreditsExhausted", err)
	}

	var used int
	if err := pool.QueryRow(t.Context(), `SELECT credits_used FROM credit_usage WHERE user_id = $1`, u.ID).
		Scan(&used); err != nil || used != 40 {
		t.Fatalf("credits_used %d (%v), want 40 unchanged", used, err)
	}
}

func TestAChargeRolledBackWithItsTransactionSpendsNothing(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	failure := errors.New("the caller's work failed")

	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if err := credits.ChargeTx(t.Context(), tx, u); err != nil {
			return err
		}

		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("transaction: %v", err)
	}

	if status, err := credits.Status(t.Context(), u); err != nil || status.Remaining != 10 {
		t.Fatalf("Status %+v (%v), want all 10 Credits", status, err)
	}
}

func TestConcurrentChargesNeverSpendMoreThanRemains(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)

	for _, tt := range []struct {
		name      string
		setup     func(user.User)
		remaining int
	}{
		{"first charge", func(user.User) {}, 10},
		{"mid-window", func(u user.User) { setUsage(t, pool, u, 7, time.Hour) }, 3},
		{"window rollover", func(u user.User) { setUsage(t, pool, u, 10, 31*24*time.Hour) }, 10},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUser(t, pool, user.PlanFree)
			tt.setup(u)

			const callers = 25

			errs := make([]error, callers)
			start := make(chan struct{})

			var wg sync.WaitGroup
			for i := range callers {
				wg.Go(func() {
					<-start

					errs[i] = charge(t, pool, credits, u)
				})
			}

			close(start)
			wg.Wait()

			succeeded := 0

			for i, err := range errs {
				switch {
				case err == nil:
					succeeded++
				case !errors.Is(err, usage.ErrCreditsExhausted):
					t.Fatalf("charge %d: %v, want success or ErrCreditsExhausted", i, err)
				}
			}

			if succeeded != tt.remaining {
				t.Fatalf("%d charges succeeded, want %d", succeeded, tt.remaining)
			}

			var used int
			if err := pool.QueryRow(t.Context(), `SELECT credits_used FROM credit_usage WHERE user_id = $1`, u.ID).
				Scan(&used); err != nil || used != usage.Allowance(u.Plan) {
				t.Fatalf("credits_used %d (%v), want the whole Allowance %d", used, err, usage.Allowance(u.Plan))
			}
		})
	}
}

func TestChargesFollowTheCreditModel(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	plans := []user.Plan{user.PlanFree, user.PlanPro}

	rapid.Check(t, func(rt *rapid.T) {
		u := newUser(t, pool, rapid.SampledFrom(plans).Draw(rt, "plan"))
		used, active := 0, false

		rt.Repeat(map[string]func(*rapid.T){
			"charge": func(rt *rapid.T) {
				allowed := !active || used < usage.Allowance(u.Plan)

				err := charge(t, pool, credits, u)
				if allowed != (err == nil) || err != nil && !errors.Is(err, usage.ErrCreditsExhausted) {
					rt.Fatalf("charge with %d used (active %v) on %s: %v", used, active, u.Plan, err)
				}

				if err == nil && !active {
					used, active = 0, true
				}

				if err == nil {
					used++
				}
			},
			"change Plan": func(rt *rapid.T) {
				u.Plan = rapid.SampledFrom(plans).Draw(rt, "newPlan")
			},
			"window elapses": func(*rapid.T) {
				if _, err := pool.Exec(
					t.Context(),
					`UPDATE credit_usage SET window_started_at = window_started_at - interval '30 days' WHERE user_id = $1`,
					u.ID,
				); err != nil {
					rt.Fatal(err)
				}

				active = false
			},
			"": func(rt *rapid.T) {
				want := usage.Allowance(u.Plan)
				if active {
					want = max(want-used, 0)
				}

				if s, err := credits.Status(t.Context(), u); err != nil || s.Remaining != want {
					rt.Fatalf("Status %+v (%v), want %d remaining", s, err, want)
				}
			},
		})
	})
}
