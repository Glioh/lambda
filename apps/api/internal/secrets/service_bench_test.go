package secrets_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/secrets"
)

// The benchmarks measure the full PostgreSQL-backed operation, including its audit row, against
// the local TEST_DATABASE_URL. Results are recorded in docs/research/agent-harness-ah76-secrets.md.

func BenchmarkPut(b *testing.B) {
	f := newFixture(b)
	u := f.newUser(b)
	value := canary()

	for b.Loop() {
		if _, err := f.svc.Put(b.Context(), u.ID, github, value); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkResolve(b *testing.B) {
	f := newFixture(b)
	u := f.newUser(b)
	run, _ := f.newRun(b, u)
	f.put(b, f.svc, u.ID, canary())

	grant := secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}

	for b.Loop() {
		v, err := f.svc.Resolve(b.Context(), grant)
		if err != nil {
			b.Fatal(err)
		}

		v.Destroy()
	}
}

func BenchmarkResolveParallel(b *testing.B) {
	f := newFixture(b)
	u := f.newUser(b)
	run, _ := f.newRun(b, u)
	f.put(b, f.svc, u.ID, canary())

	grant := secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := f.svc.Resolve(b.Context(), grant); err != nil {
				b.Error(err)

				return
			}
		}
	})
}

// BenchmarkRotate reports the cost per re-wrapped envelope: each iteration rotates one envelope
// inside a single Rotate pass over b.N envelopes held under the retired KEK.
func BenchmarkRotate(b *testing.B) {
	f := newFixture(b)
	ctx := b.Context()

	// One secret per User and purpose: seed b.N Users with envelopes under k1, directly in SQL
	// for setup speed, then put each value through the service.
	ids := make([]uuid.UUID, b.N)
	for i := range ids {
		ids[i] = uuid.New()
	}

	if _, err := f.pool.Exec(ctx, `INSERT INTO users (id, workos_user_id)
		SELECT id, 'bench_' || id FROM unnest($1::uuid[]) AS id`, ids); err != nil {
		b.Fatal(err)
	}

	value := canary()
	for _, id := range ids {
		f.put(b, f.svc, id, value)
	}

	rotating := f.service(b, "k2", "k1", "k2")

	b.ResetTimer()

	report, err := rotating.Rotate(ctx, 100)

	b.StopTimer()

	if err != nil || report.Rewrapped != b.N || report.Remaining != 0 {
		b.Fatalf("report=%+v err=%v", report, err)
	}
}
