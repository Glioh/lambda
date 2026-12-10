package secrets_test

import (
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
)

func TestOwnerOperationsNeverReturnValues(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := f.newUser(t)
	first, second := canary(), canary()

	created := f.put(t, f.svc, u.ID, first)
	replaced := f.put(t, f.svc, u.ID, second)

	if created.Version != 1 || replaced.Version != 2 || replaced.ID != created.ID || created.Revoked {
		t.Fatalf("created=%+v replaced=%+v", created, replaced)
	}

	revoked, err := f.svc.Revoke(ctx, u.ID, github)
	if err != nil || !revoked.Revoked || revoked.Version != 2 {
		t.Fatalf("revoke=%+v err=%v", revoked, err)
	}

	if again, err := f.svc.Revoke(ctx, u.ID, github); err != nil || !again.Revoked {
		t.Fatalf("second revoke=%+v err=%v", again, err)
	}

	list, err := f.svc.List(ctx, u.ID)
	if err != nil || len(list) != 1 || !list[0].Revoked || list[0].LastResolvedAt != nil {
		t.Fatalf("list=%+v err=%v", list, err)
	}

	if restored := f.put(t, f.svc, u.ID, first); restored.Version != 3 || restored.Revoked {
		t.Fatalf("replacing a revoked secret=%+v", restored)
	}

	encoded, _ := json.Marshal([]any{created, replaced, revoked, list})
	if strings.Contains(string(encoded), first) || strings.Contains(string(encoded), second) {
		t.Fatal("metadata contains a value")
	}

	if err := f.svc.Delete(ctx, u.ID, github); err != nil {
		t.Fatal(err)
	}

	if list, err := f.svc.List(ctx, u.ID); err != nil || len(list) != 0 {
		t.Fatalf("after delete list=%+v err=%v", list, err)
	}

	for name, err := range map[string]error{
		"delete_missing": f.svc.Delete(ctx, u.ID, github),
		"revoke_missing": errOf(f.svc.Revoke(ctx, u.ID, github)),
		"bad_purpose":    f.svc.Delete(ctx, u.ID, "aws"),
	} {
		if !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s: err=%v", name, err)
		}
	}

	// History survives deletion and holds only content-free facts.
	if n := f.count(t, `SELECT count(*) FROM secret_access_events WHERE user_id = $1`, u.ID); n != 6 {
		t.Fatalf("audit rows=%d, want put,put,revoke,revoke,put,delete", n)
	}

	for _, rows := range []string{f.rows(t), f.logs.String()} {
		if strings.Contains(rows, first) || strings.Contains(rows, second) {
			t.Fatal("a value reached a row or a log")
		}
	}
}

func errOf[T any](_ T, err error) error { return err }

func TestPutRejectsInvalidValues(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)

	for name, value := range map[string]string{
		"empty": "", "space": "ghp a", "newline": "ghp\n", "nul": "ghp\x00", "unicode": "ghpé",
		"too_long": strings.Repeat("a", secrets.MaxValueBytes+1),
	} {
		if _, err := f.svc.Put(t.Context(), u.ID, github, value); !errors.Is(err, secrets.ErrInvalid) {
			t.Errorf("%s: err=%v", name, err)
		}
	}

	if _, err := f.svc.Put(t.Context(), u.ID, "aws", "token"); !errors.Is(err, secrets.ErrInvalid) {
		t.Errorf("unknown purpose: err=%v", err)
	}

	if _, err := f.svc.Put(t.Context(), u.ID, github, strings.Repeat("~", secrets.MaxValueBytes)); err != nil {
		t.Errorf("maximum value refused: %v", err)
	}
}

func TestResolveRequiresARunningRunOfTheOwner(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	owner, other := f.newUser(t), f.newUser(t)
	run, _ := f.newRun(t, owner)
	otherRun, _ := f.newRun(t, other)
	value := canary()
	f.put(t, f.svc, owner.ID, value)

	got, err := f.svc.Resolve(ctx, secrets.Grant{UserID: owner.ID, RunID: run.ID, Purpose: github})
	if err != nil || got.Reveal() != value {
		t.Fatalf("owner resolve err=%v", err)
	}

	if list, _ := f.svc.List(ctx, owner.ID); len(list) != 1 || list[0].LastResolvedAt == nil {
		t.Fatalf("list after resolve=%+v", list)
	}

	if n := f.count(t, `SELECT count(*) FROM secret_access_events
		WHERE action = 'resolve' AND outcome = 'allowed' AND run_id = $1`, run.ID); n != 1 {
		t.Fatalf("allowed resolve audit rows=%d", n)
	}

	for name, tc := range map[string]struct {
		grant secrets.Grant
		want  error
	}{
		"other_user_no_secret":   {secrets.Grant{UserID: other.ID, RunID: otherRun.ID, Purpose: github}, secrets.ErrNotFound},
		"foreign_run":            {secrets.Grant{UserID: owner.ID, RunID: otherRun.ID, Purpose: github}, secrets.ErrDenied},
		"unknown_run":            {secrets.Grant{UserID: owner.ID, RunID: uuid.New(), Purpose: github}, secrets.ErrDenied},
		"no_run":                 {secrets.Grant{UserID: owner.ID, Purpose: github}, secrets.ErrDenied},
		"no_user":                {secrets.Grant{RunID: run.ID, Purpose: github}, secrets.ErrDenied},
		"unknown_purpose":        {secrets.Grant{UserID: owner.ID, RunID: run.ID, Purpose: "aws"}, secrets.ErrDenied},
		"other_user_owners_run":  {secrets.Grant{UserID: other.ID, RunID: run.ID, Purpose: github}, secrets.ErrNotFound},
		"unknown_user_valid_run": {secrets.Grant{UserID: uuid.New(), RunID: run.ID, Purpose: github}, secrets.ErrNotFound},
	} {
		v, err := f.svc.Resolve(ctx, tc.grant)
		if !errors.Is(err, tc.want) || v.Reveal() != "" {
			t.Errorf("%s: err=%v want %v", name, err, tc.want)
		}
	}

	// Once the other User has a secret, the owner's run still cannot resolve it.
	f.put(t, f.svc, other.ID, canary())

	if _, err := f.svc.Resolve(ctx, secrets.Grant{UserID: other.ID, RunID: run.ID, Purpose: github}); !errors.Is(
		err, secrets.ErrDenied,
	) {
		t.Fatalf("cross-User run resolve err=%v", err)
	}

	if _, err := f.runs.Cancel(ctx, owner, run.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Resolve(ctx, secrets.Grant{UserID: owner.ID, RunID: run.ID, Purpose: github}); !errors.Is(
		err, secrets.ErrDenied,
	) {
		t.Fatalf("cancelled run resolve err=%v", err)
	}

	if n := f.count(t, `SELECT count(*) FROM secret_access_events WHERE outcome = 'denied'`); n != 4 {
		t.Fatalf("denied audit rows=%d, want 4 (foreign, unknown, cross-User, cancelled runs)", n)
	}

	if strings.Contains(f.rows(t), value) || strings.Contains(f.logs.String(), value) {
		t.Fatal("a value reached a row or a log")
	}
}

// A revoke that commits while a resolve waits for the row is seen by that resolve: no value is
// released after a revoke commits.
func TestResolveWaitingOnRevokeIsDenied(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := f.newUser(t)
	run, _ := f.newRun(t, u)
	f.put(t, f.svc, u.ID, canary())

	revoker, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = revoker.Rollback(ctx) }()

	if _, err := revoker.Exec(ctx, `UPDATE user_secrets SET revoked_at = clock_timestamp() WHERE user_id = $1`,
		u.ID); err != nil {
		t.Fatal(err)
	}

	result := make(chan error, 1)

	go func() {
		_, err := f.svc.Resolve(ctx, secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github})
		result <- err
	}()

	databasetest.WaitUntilBlockedBy(t, f.pool, revoker)

	if err := revoker.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-result; !errors.Is(err, secrets.ErrDenied) {
		t.Fatalf("resolve after a concurrent revoke err=%v", err)
	}
}

// Under concurrent resolves, every resolve that starts after Revoke returns is denied, and the
// audit records exactly the released values.
func TestRevokeRacesResolve(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := f.newUser(t)
	run, _ := f.newRun(t, u)
	value := canary()
	f.put(t, f.svc, u.ID, value)

	var (
		revoked             atomic.Bool
		released, afterward atomic.Int32
		wg                  sync.WaitGroup
	)

	grant := secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}

	for range 8 {
		wg.Go(func() {
			for range 25 {
				startedAfter := revoked.Load()

				v, err := f.svc.Resolve(ctx, grant)
				switch {
				case err == nil && v.Reveal() == value:
					released.Add(1)

					if startedAfter {
						afterward.Add(1)
					}
				case errors.Is(err, secrets.ErrDenied):
				default:
					t.Errorf("resolve err=%v", err)
				}
			}
		})
	}

	for released.Load() < 20 && !t.Failed() {
		runtime.Gosched()
	}

	if _, err := f.svc.Revoke(ctx, u.ID, github); err != nil {
		t.Error(err)
	}

	revoked.Store(true)
	wg.Wait()

	if afterward.Load() != 0 {
		t.Fatalf("%d values released to resolves that started after the revoke returned", afterward.Load())
	}

	if n := f.count(
		t,
		`SELECT count(*) FROM secret_access_events WHERE action = 'resolve' AND outcome = 'allowed'`,
	); n !=
		int(
			released.Load(),
		) {
		t.Fatalf("allowed audit rows=%d released=%d", n, released.Load())
	}
}

// Concurrent replaces and resolves: every resolve opens one of the written values; no torn or
// mixed envelope is ever observed; concurrent first puts create exactly one row.
func TestConcurrentPutsAndResolves(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := f.newUser(t)
	run, _ := f.newRun(t, u)

	values := make([]string, 16)
	for i := range values {
		values[i] = canary()
	}

	var wg sync.WaitGroup

	for _, value := range values {
		wg.Go(func() {
			if _, err := f.svc.Put(ctx, u.ID, github, value); err != nil {
				t.Error(err)
			}
		})
	}

	written := make(map[string]bool, len(values))
	for _, v := range values {
		written[v] = true
	}

	for range 4 {
		wg.Go(func() {
			for range 20 {
				v, err := f.svc.Resolve(ctx, secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github})
				if errors.Is(err, secrets.ErrNotFound) {
					continue
				}

				if err != nil || !written[v.Reveal()] {
					t.Errorf("resolve err=%v (value written: %t)", err, err == nil && written[v.Reveal()])
				}
			}
		})
	}

	wg.Wait()

	list, err := f.svc.List(ctx, u.ID)
	if err != nil || len(list) != 1 || int(list[0].Version) != len(values) {
		t.Fatalf("list=%+v err=%v, want one secret at version %d", list, err, len(values))
	}
}

// A tampered or swapped envelope fails closed, is audited as denied and logs no content.
func TestIntegrityFailuresFailClosed(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	a, b := f.newUser(t), f.newUser(t)
	runA, _ := f.newRun(t, a)
	runB, _ := f.newRun(t, b)
	valueA, valueB := canary(), canary()
	f.put(t, f.svc, a.ID, valueA)
	f.put(t, f.svc, b.ID, valueB)

	// Give B's row A's envelope (same KEK, same version): the AAD binds User and secret ID.
	if _, err := f.pool.Exec(ctx, `UPDATE user_secrets SET envelope =
		(SELECT envelope FROM user_secrets WHERE user_id = $1) WHERE user_id = $2`, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}

	// Flip one ciphertext byte of A's envelope.
	if _, err := f.pool.Exec(ctx, `UPDATE user_secrets
		SET envelope = set_byte(envelope, length(envelope) - 1, get_byte(envelope, length(envelope) - 1) # 1)
		WHERE user_id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}

	for name, grant := range map[string]secrets.Grant{
		"tampered": {UserID: a.ID, RunID: runA.ID, Purpose: github},
		"swapped":  {UserID: b.ID, RunID: runB.ID, Purpose: github},
	} {
		v, err := f.svc.Resolve(ctx, grant)
		if !errors.Is(err, secrets.ErrIntegrity) || v.Reveal() != "" {
			t.Errorf("%s: err=%v", name, err)
		}

		if strings.Contains(err.Error(), valueA) || strings.Contains(err.Error(), valueB) {
			t.Errorf("%s: error contains a value", name)
		}
	}

	if n := f.count(
		t,
		`SELECT count(*) FROM secret_access_events WHERE action = 'resolve' AND outcome = 'denied'`,
	); n != 2 {
		t.Fatalf("denied audit rows=%d", n)
	}

	logs := f.logs.String()
	if !strings.Contains(logs, "secret envelope rejected") || strings.Contains(logs, valueA) ||
		strings.Contains(logs, valueB) {
		t.Fatalf("integrity logs missing or leaking: %s", logs)
	}
}

// Deleting a Chat removes its runs: the secret survives, its audit loses the run link and the
// deleted run can no longer resolve. Deleting the User removes the secret and its history.
func TestChatAndUserDeletion(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u, bystander := f.newUser(t), f.newUser(t)
	run, workspaceID := f.newRun(t, u)
	bystanderRun, _ := f.newRun(t, bystander)
	f.put(t, f.svc, u.ID, canary())
	f.put(t, f.svc, bystander.ID, canary())

	grant := secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}
	if _, err := f.svc.Resolve(ctx, grant); err != nil {
		t.Fatal(err)
	}

	if err := f.projects.Delete(ctx, u.ID, workspaceID); err != nil {
		t.Fatal(err)
	}

	if n := f.count(t, `SELECT count(*) FROM secret_access_events WHERE run_id = $1`, run.ID); n != 0 {
		t.Fatalf("audit rows still linked to a deleted run: %d", n)
	}

	if n := f.count(t, `SELECT count(*) FROM secret_access_events WHERE user_id = $1 AND action = 'resolve'`,
		u.ID); n != 1 {
		t.Fatalf("resolve history after Chat deletion=%d", n)
	}

	if _, err := f.svc.Resolve(ctx, grant); !errors.Is(err, secrets.ErrDenied) {
		t.Fatalf("resolve for a deleted run err=%v", err)
	}

	if list, err := f.svc.List(ctx, u.ID); err != nil || len(list) != 1 {
		t.Fatalf("secret after Chat deletion=%+v err=%v", list, err)
	}

	if _, err := f.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}

	for _, table := range []string{"user_secrets", "secret_access_events"} {
		if n := f.count(t, `SELECT count(*) FROM `+table+` WHERE user_id = $1`, u.ID); n != 0 {
			t.Fatalf("%s rows survived User deletion: %d", table, n)
		}
	}

	if _, err := f.svc.Resolve(
		ctx,
		secrets.Grant{UserID: bystander.ID, RunID: bystanderRun.ID, Purpose: github},
	); err != nil {
		t.Fatalf("another User's secret was affected: %v", err)
	}
}

// Rotation re-wraps every envelope under the new KEK while concurrent reads keep succeeding;
// afterwards a ring without the retired KEK opens everything.
func TestRotationDuringReads(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	type owned struct {
		grant secrets.Grant
		value string
	}

	var all []owned

	for range 12 {
		u := f.newUser(t)
		run, _ := f.newRun(t, u)
		value := canary()
		f.put(t, f.svc, u.ID, value)
		all = append(all, owned{secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}, value})
	}

	rotating := f.service(t, "k2", "k1", "k2")

	var (
		wg   sync.WaitGroup
		done atomic.Bool
	)

	for i := range 4 {
		wg.Go(func() {
			for n := i; !done.Load() || n < i+len(all); n++ {
				o := all[n%len(all)]

				v, err := rotating.Resolve(ctx, o.grant)
				if err != nil || v.Reveal() != o.value {
					t.Errorf("resolve during rotation err=%v", err)

					return
				}
			}
		})
	}

	// A replace under the new ring writes the active KEK directly; rotation leaves it alone.
	f.put(t, rotating, all[0].grant.UserID, all[0].value)

	report, err := rotating.Rotate(ctx, 5)

	done.Store(true)
	wg.Wait()

	if err != nil || report.Remaining != 0 || report.Rewrapped+report.Skipped != len(all)-1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}

	if n := f.count(t, `SELECT count(*) FROM user_secrets WHERE kek_id <> 'k2'`); n != 0 {
		t.Fatalf("%d envelopes left under k1", n)
	}

	retired := f.service(t, "k2", "k2")

	for _, o := range all {
		v, err := retired.Resolve(ctx, o.grant)
		if err != nil || v.Reveal() != o.value {
			t.Fatalf("resolve without the retired KEK err=%v", err)
		}
	}

	if again, err := retired.Rotate(ctx, 5); err != nil || again != (secrets.RotationReport{}) {
		t.Fatalf("second rotation=%+v err=%v", again, err)
	}

	if n := f.count(t, `SELECT count(*) FROM secret_access_events WHERE action = 'rotate'`); n != report.Rewrapped {
		t.Fatalf("rotate audit rows=%d rewrapped=%d", n, report.Rewrapped)
	}
}

// An envelope under a KEK missing from the ring is skipped and reported, never rewritten.
func TestRotationReportsUnopenableEnvelopes(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u := f.newUser(t)
	f.put(t, f.service(t, "k0", "k0"), u.ID, canary())
	f.put(t, f.svc, f.newUser(t).ID, canary())

	report, err := f.service(t, "k2", "k1", "k2").Rotate(ctx, 1)
	if err != nil || report.Rewrapped != 1 || report.Skipped != 1 || report.Remaining != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}

	if !strings.Contains(f.logs.String(), "secret envelope not rotated") {
		t.Fatal("unopenable envelope not logged")
	}
}
