package usage_test

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// linkedDirectory reports every WorkOS external_id sync as done.
type linkedDirectory struct{}

func (linkedDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

func TestPlanDrivesTheCreditAllowance(t *testing.T) {
	if got := usage.Allowance(user.PlanFree); got != 10 {
		t.Errorf("Free allowance = %d, want 10", got)
	}

	if got := usage.Allowance(user.PlanPro); got != 100 {
		t.Errorf("Pro allowance = %d, want 100", got)
	}
}

func TestStatus(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler))
	credits := usage.NewService(pool)

	cases := []struct {
		name          string
		plan          user.Plan
		startedAgo    time.Duration // zero: no credit_usage row
		used          int
		wantRemaining int
		wantWindow    bool
	}{
		{name: "Free User who has spent nothing", plan: user.PlanFree, wantRemaining: 10},
		{name: "Pro User who has spent nothing", plan: user.PlanPro, wantRemaining: 100},
		{
			name:          "active window",
			plan:          user.PlanFree,
			startedAgo:    24 * time.Hour,
			used:          3,
			wantRemaining: 7,
			wantWindow:    true,
		},
		{
			name:          "exhausted window",
			plan:          user.PlanFree,
			startedAgo:    time.Hour,
			used:          10,
			wantRemaining: 0,
			wantWindow:    true,
		},
		{
			name:          "Plan shrank below Credits spent",
			plan:          user.PlanFree,
			startedAgo:    time.Hour,
			used:          40,
			wantRemaining: 0,
			wantWindow:    true,
		},
		{
			name:          "elapsed window",
			plan:          user.PlanFree,
			startedAgo:    31 * 24 * time.Hour,
			used:          10,
			wantRemaining: 10,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()

			u, err := users.Provision(ctx, "user_"+c.name)
			if err != nil {
				t.Fatal(err)
			}

			u.Plan = c.plan

			var startedAt time.Time
			if c.startedAgo > 0 {
				if err := pool.QueryRow(ctx, `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
					VALUES ($1, now() - $2::interval, $3) RETURNING window_started_at`, u.ID, c.startedAgo, c.used).
					Scan(&startedAt); err != nil {
					t.Fatal(err)
				}
			}

			status, err := credits.Status(ctx, u)
			if err != nil {
				t.Fatal(err)
			}

			if status.Allowance != usage.Allowance(c.plan) || status.Remaining != c.wantRemaining {
				t.Fatalf(
					"Status = %+v, want allowance %d and %d remaining",
					status,
					usage.Allowance(c.plan),
					c.wantRemaining,
				)
			}

			if (status.WindowEndsAt != nil) != c.wantWindow {
				t.Fatalf("WindowEndsAt = %v, want window %v", status.WindowEndsAt, c.wantWindow)
			}

			if c.wantWindow && !status.WindowEndsAt.Equal(startedAt.Add(30*24*time.Hour)) {
				t.Fatalf("WindowEndsAt = %v, want 30 days after %v", status.WindowEndsAt, startedAt)
			}
		})
	}
}

// dstZoneSwitchingOn returns a POSIX time zone, five hours behind UTC, that starts
// daylight saving time at midnight on day's date. Postgres accepts it as a session
// TimeZone, so a test can put a DST change inside a Usage Window whatever today is.
func dstZoneSwitchingOn(day time.Time) string {
	// POSIX "Jn" counts days 1 to 365 and never counts 29 February.
	n := day.YearDay()
	if leap := day.Year()%4 == 0 && (day.Year()%100 != 0 || day.Year()%400 == 0); leap && n > 59 {
		n--
	}

	return fmt.Sprintf("XST5XDT,J%d/0,J%d/0", n, (n+180-1)%365+1)
}

func TestUsageWindowLastsThirtyDaysInEverySessionTimeZone(t *testing.T) {
	pool := databasetest.New(t)
	ctx := t.Context()

	u, err := user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)).Provision(ctx, "user_dst")
	if err != nil {
		t.Fatal(err)
	}

	var started time.Time
	if err := pool.QueryRow(ctx, `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
		VALUES ($1, now() - interval '10 days', 1) RETURNING window_started_at`, u.ID).Scan(&started); err != nil {
		t.Fatal(err)
	}

	// Interval arithmetic in days follows the session time zone's calendar, so a
	// spring-forward change inside the window would end it an hour early.
	cfg, err := pgxpool.ParseConfig(pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}

	cfg.ConnConfig.RuntimeParams["timezone"] = dstZoneSwitchingOn(time.Now().AddDate(0, 0, -5))

	dstPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dstPool.Close()

	status, err := usage.NewService(dstPool).Status(ctx, u)
	if err != nil {
		t.Fatal(err)
	}

	if want := started.Add(30 * 24 * time.Hour); status.WindowEndsAt == nil || !status.WindowEndsAt.Equal(want) {
		t.Fatalf("WindowEndsAt = %v, want %v, exactly 30 days after the window started", status.WindowEndsAt, want)
	}
}
