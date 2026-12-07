package user_test

import (
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func TestProvisionCreatesAFreeUserOnceAndReturnsItAfterwards(t *testing.T) {
	users := user.NewService(databasetest.New(t))
	ctx := t.Context()
	first, err := users.Provision(ctx, "user_01")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == uuid.Nil || first.WorkOSUserID != "user_01" || first.Plan != user.PlanFree {
		t.Fatalf("provisioned %+v, want a new Free User for user_01", first)
	}
	again, err := users.Provision(ctx, "user_01")
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("second Provision returned %+v, want %+v", again, first)
	}
	other, err := users.Provision(ctx, "user_02")
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == first.ID {
		t.Fatal("different WorkOS users share a Lambda User")
	}
}

func TestConcurrentFirstProvisionCreatesExactlyOneUser(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool)
	const callers = 32
	results := make([]user.User, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start
			results[i], errs[i] = users.Provision(t.Context(), "user_concurrent")
		})
	}
	close(start)
	wg.Wait()
	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if results[i] != results[0] {
			t.Fatalf("caller %d got %+v, caller 0 got %+v", i, results[i], results[0])
		}
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("%d Users created, want 1", rows)
	}
}

func TestProvisionReturnsTheStoredPlan(t *testing.T) {
	pool := databasetest.New(t)
	users := user.NewService(pool)
	created, err := users.Provision(t.Context(), "user_pro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET plan = 'pro' WHERE id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	got, err := users.Provision(t.Context(), "user_pro")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != user.PlanPro {
		t.Fatalf("Plan = %q, want pro", got.Plan)
	}
}

func TestProvisionRejectsAnEmptyWorkOSUserID(t *testing.T) {
	if _, err := user.NewService(databasetest.New(t)).Provision(t.Context(), ""); err == nil {
		t.Fatal("want an error for an empty WorkOS user ID")
	}
}
