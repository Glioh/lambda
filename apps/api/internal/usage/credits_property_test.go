package usage_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// windowMinutes is the Usage Window length, 30 days, in the whole minutes the property
// generates. The INSERT and the Status query run milliseconds apart, so a window started
// exactly windowMinutes ago has always just elapsed and one started a minute later has not.
const windowMinutes = 30 * 24 * 60

// TestStatusFollowsTheUsageWindowRules checks Status against the Credit rules for any Plan,
// spend and window age: a User has their full Allowance outside a Usage Window, and inside
// one the Allowance less what they spent, never below zero. Spending more never raises
// what remains, and a Plan change moves only the Allowance, not the window.
func TestStatusFollowsTheUsageWindowRules(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler))
	credits := usage.NewService(pool)
	otherPlan := map[user.Plan]user.Plan{user.PlanFree: user.PlanPro, user.PlanPro: user.PlanFree}

	status := func(rt *rapid.T, u user.User) usage.Status {
		rt.Helper()

		s, err := credits.Status(t.Context(), u)
		if err != nil {
			rt.Fatal(err)
		}

		if s.Allowance != usage.Allowance(u.Plan) || s.Remaining < 0 || s.Remaining > s.Allowance {
			rt.Fatalf("Status %+v for a %s User, want 0 to %d remaining", s, u.Plan, usage.Allowance(u.Plan))
		}

		return s
	}

	rapid.Check(t, func(rt *rapid.T) {
		u, err := users.Provision(t.Context(), "user_"+uuid.NewString())
		if err != nil {
			rt.Fatal(err)
		}

		u.Plan = rapid.SampledFrom([]user.Plan{user.PlanFree, user.PlanPro}).Draw(rt, "plan")
		spent := rapid.Bool().Draw(rt, "spent")
		used := rapid.IntRange(0, 250).Draw(rt, "used")
		startedMinutesAgo := rapid.OneOf(
			rapid.IntRange(0, 2*windowMinutes),
			rapid.IntRange(windowMinutes-1, windowMinutes+1),
		).Draw(rt, "startedMinutesAgo")

		var started time.Time
		if spent {
			if err := pool.QueryRow(t.Context(), `INSERT INTO credit_usage (user_id, window_started_at, credits_used)
				VALUES ($1, now() - make_interval(mins => $2), $3) RETURNING window_started_at`,
				u.ID, startedMinutesAgo, used).Scan(&started); err != nil {
				rt.Fatal(err)
			}
		}

		active := spent && startedMinutesAgo < windowMinutes
		remainingFor := func(plan user.Plan, used int) int {
			if !active {
				return usage.Allowance(plan)
			}

			return max(usage.Allowance(plan)-used, 0)
		}

		before := status(rt, u)
		if before.Remaining != remainingFor(u.Plan, used) || (before.WindowEndsAt != nil) != active ||
			active && !before.WindowEndsAt.Equal(started.Add(30*24*time.Hour)) {
			rt.Fatalf("Status %+v, want %d remaining and a window ending 30 days after %v (active %v)",
				before, remainingFor(u.Plan, used), started, active)
		}

		if spent {
			more := rapid.IntRange(1, 50).Draw(rt, "spentMore")
			if _, err := pool.Exec(t.Context(),
				`UPDATE credit_usage SET credits_used = credits_used + $2 WHERE user_id = $1`, u.ID, more); err != nil {
				rt.Fatal(err)
			}

			used += more
		}

		after := status(rt, u)
		if after.Remaining > before.Remaining || !sameWindow(after, before) {
			rt.Fatalf("spending more moved Status from %+v to %+v", before, after)
		}

		changed := u
		changed.Plan = otherPlan[u.Plan]

		replanned := status(rt, changed)
		if replanned.Remaining != remainingFor(changed.Plan, used) || !sameWindow(replanned, after) {
			rt.Fatalf("Plan change from %s moved Status from %+v to %+v", u.Plan, after, replanned)
		}
	})
}

func sameWindow(a, b usage.Status) bool {
	if a.WindowEndsAt == nil || b.WindowEndsAt == nil {
		return a.WindowEndsAt == b.WindowEndsAt
	}

	return a.WindowEndsAt.Equal(*b.WindowEndsAt)
}
