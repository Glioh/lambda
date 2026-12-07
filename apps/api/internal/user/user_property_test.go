package user_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// TestProvisionMapsEachWorkOSUserToExactlyOneLambdaUser provisions random batches of
// WorkOS users concurrently, with repeats. Every request for one WorkOS user must get the
// same Lambda User, different WorkOS users must never share one, and exactly one row must
// exist per WorkOS user.
func TestProvisionMapsEachWorkOSUserToExactlyOneLambdaUser(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool, &fakeDirectory{}, discardLogs())

	rapid.Check(t, func(rt *rapid.T) {
		// The prefix keeps this case's WorkOS users apart from earlier cases' rows.
		prefix := uuid.NewString() + "/"
		requests := rapid.SliceOfN(rapid.SampledFrom([]string{"a", "b", "c", "d", "e"}), 1, 16).
			Draw(rt, "workosUsers")

		got := make([]user.User, len(requests))
		errs := make([]error, len(requests))

		var wg sync.WaitGroup
		for i, id := range requests {
			wg.Go(func() { got[i], errs[i] = users.Provision(t.Context(), prefix+id) })
		}

		wg.Wait()

		lambdaUserOf := map[string]uuid.UUID{}
		workosUserOf := map[uuid.UUID]string{}

		for i, id := range requests {
			if errs[i] != nil {
				rt.Fatalf("Provision(%q): %v", id, errs[i])
			}

			u := got[i]
			if u.WorkOSUserID != prefix+id || u.Plan != user.PlanFree {
				rt.Fatalf("Provision(%q) = %+v", id, u)
			}

			if seen, ok := lambdaUserOf[id]; ok && seen != u.ID {
				rt.Fatalf("WorkOS user %q resolved to Lambda Users %s and %s", id, seen, u.ID)
			}

			if seen, ok := workosUserOf[u.ID]; ok && seen != id {
				rt.Fatalf("Lambda User %s shared by WorkOS users %q and %q", u.ID, seen, id)
			}

			lambdaUserOf[id], workosUserOf[u.ID] = u.ID, id
		}

		if n := count(
			t,
			pool,
			`SELECT count(*) FROM users WHERE starts_with(workos_user_id, $1)`,
			prefix,
		); n != len(
			lambdaUserOf,
		) {
			rt.Fatalf("%d Users for %d WorkOS users", n, len(lambdaUserOf))
		}
	})
}

// syncModel is what a User's external_id sync should have reached.
type syncModel int

const (
	syncPending syncModel = iota
	syncDone
	syncConflict
)

// TestExternalIDSyncFollowsItsStateMachine runs random sequences of requests from a few
// WorkOS users while WorkOS succeeds, fails transiently, or reports a conflict. Provision
// must never fail, call WorkOS only while a User's sync is pending, and record exactly the
// state the outcomes lead to: a success or a conflict ends the sync; a failure keeps it
// pending.
func TestExternalIDSyncFollowsItsStateMachine(t *testing.T) {
	pool := databasetest.New(t)
	directory := &fakeDirectory{}
	users := user.NewService(pool, directory, discardLogs())
	outcomes := []string{"success", "transient failure", "conflict"}

	rapid.Check(t, func(rt *rapid.T) {
		prefix := uuid.NewString() + "/"
		model := map[string]syncModel{}
		lambdaUserOf := map[string]uuid.UUID{}

		rt.Repeat(map[string]func(*rapid.T){
			"request": func(rt *rapid.T) {
				id := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, "workosUser")
				outcome := rapid.SampledFrom(outcomes).Draw(rt, "workosOutcome")

				directory.mu.Lock()
				directory.results = []error{nil}

				switch outcome {
				case "transient failure":
					directory.results = []error{errors.New("WorkOS unavailable")}
				case "conflict":
					directory.results = []error{
						&auth.ExternalIDConflictError{WorkOSUserID: prefix + id, ExternalID: "legacy"},
					}
				}

				calls := len(directory.calls)
				directory.mu.Unlock()

				u, err := users.Provision(t.Context(), prefix+id)
				if err != nil {
					rt.Fatalf("Provision(%q): %v", id, err)
				}

				if seen, ok := lambdaUserOf[id]; ok && seen != u.ID {
					rt.Fatalf("WorkOS user %q moved from Lambda User %s to %s", id, seen, u.ID)
				}

				lambdaUserOf[id] = u.ID

				called := directory.callCount() > calls
				if pending := model[id] == syncPending; called != pending {
					rt.Fatalf("WorkOS called %v for a User whose sync pending is %v", called, pending)
				}

				if called {
					switch outcome {
					case "success":
						model[id] = syncDone
					case "conflict":
						model[id] = syncConflict
					}
				}
			},
			"": func(rt *rapid.T) {
				for id, want := range model {
					s := syncStateOf(t, pool, lambdaUserOf[id])
					if s.synced != (want == syncDone) || (s.conflict != nil) != (want == syncConflict) {
						rt.Fatalf("WorkOS user %q: stored sync state %+v, want %v", id, s, want)
					}
				}
			},
		})
	})
}

func TestConcurrentSyncsWithMixedOutcomesSettleOnOneState(t *testing.T) {
	pool := databasetest.New(t)

	const callers = 16

	// Half the concurrent first requests hear success from WorkOS and half a conflict, as
	// if the WorkOS user changed while they were in flight.
	directory := &fakeDirectory{}

	for i := range callers {
		var err error
		if i%2 == 0 {
			err = &auth.ExternalIDConflictError{WorkOSUserID: "user_mixed", ExternalID: "legacy"}
		}

		directory.results = append(directory.results, err)
	}

	users := user.NewService(pool, directory, discardLogs())

	var wg sync.WaitGroup

	errs := make([]error, callers)
	ids := make([]uuid.UUID, callers)

	for i := range callers {
		wg.Go(func() {
			var u user.User

			u, errs[i] = users.Provision(t.Context(), "user_mixed")
			ids[i] = u.ID
		})
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil || ids[i] != ids[0] {
			t.Fatalf("caller %d: User %s, error %v; want User %s", i, ids[i], err, ids[0])
		}
	}

	// The first recorded outcome wins; the schema rejects holding both.
	if s := syncStateOf(t, pool, ids[0]); s.synced == (s.conflict != nil) {
		t.Fatalf("sync state %+v, want exactly one of synced or conflict", s)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}
