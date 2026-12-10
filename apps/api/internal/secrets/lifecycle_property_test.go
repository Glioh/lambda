package secrets_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// modelSecret is the whole rule set: a User has at most one secret per purpose; put sets the
// value, bumps the version and clears revocation; revoke denies resolution; delete forgets it;
// resolution through a User's own running run returns the current value and never another's.
type modelSecret struct {
	value   string
	version int32
	revoked bool
}

func TestSecretLifecycleMatchesModel(t *testing.T) {
	f := newFixture(t)
	users := []user.User{f.newUser(t), f.newUser(t)}
	grants := make([]secrets.Grant, len(users))

	for i, u := range users {
		run, _ := f.newRun(t, u)
		grants[i] = secrets.Grant{UserID: u.ID, RunID: run.ID, Purpose: github}
	}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		if _, err := f.pool.Exec(ctx, `DELETE FROM user_secrets WHERE user_id = ANY($1)`,
			[]uuid.UUID{users[0].ID, users[1].ID}); err != nil {
			rt.Fatal(err)
		}

		model := map[int]*modelSecret{}
		values := rapid.SampledFrom([]string{"ghp_alpha", "ghp_beta", "github_pat_gamma", "x"})
		who := rapid.IntRange(0, len(users)-1)

		rt.Repeat(map[string]func(*rapid.T){
			"put": func(rt *rapid.T) {
				i, value := who.Draw(rt, "user"), values.Draw(rt, "value")

				m, err := f.svc.Put(ctx, users[i].ID, github, value)
				if err != nil {
					rt.Fatal(err)
				}

				if model[i] == nil {
					model[i] = &modelSecret{}
				}

				model[i].value, model[i].revoked = value, false
				model[i].version++

				if m.Version != model[i].version || m.Revoked {
					rt.Fatalf("put metadata=%+v model=%+v", m, *model[i])
				}
			},
			"revoke": func(rt *rapid.T) {
				i := who.Draw(rt, "user")

				_, err := f.svc.Revoke(ctx, users[i].ID, github)
				if model[i] == nil {
					expect(rt, err, secrets.ErrNotFound)

					return
				}

				expect(rt, err, nil)

				model[i].revoked = true
			},
			"delete": func(rt *rapid.T) {
				i := who.Draw(rt, "user")

				err := f.svc.Delete(ctx, users[i].ID, github)
				if model[i] == nil {
					expect(rt, err, secrets.ErrNotFound)

					return
				}

				expect(rt, err, nil)
				delete(model, i)
			},
			"resolve": func(rt *rapid.T) {
				i, runOf := who.Draw(rt, "user"), who.Draw(rt, "run_of")
				grant := secrets.Grant{UserID: users[i].ID, RunID: grants[runOf].RunID, Purpose: github}

				v, err := f.svc.Resolve(ctx, grant)

				switch {
				case model[i] == nil:
					expect(rt, err, secrets.ErrNotFound)
				case model[i].revoked || runOf != i:
					expect(rt, err, secrets.ErrDenied)
				default:
					expect(rt, err, nil)

					if v.Reveal() != model[i].value {
						rt.Fatalf("resolved a value other than the current one for user %d", i)
					}
				}
			},
			"": func(rt *rapid.T) {
				for i, u := range users {
					list, err := f.svc.List(ctx, u.ID)
					if err != nil {
						rt.Fatal(err)
					}

					want := model[i]
					if (want == nil) != (len(list) == 0) || (want != nil && (len(list) != 1 ||
						list[0].Version != want.version || list[0].Revoked != want.revoked)) {
						rt.Fatalf("user %d list=%+v model=%s", i, list, describe(want))
					}
				}
			},
		})
	})
}

func expect(rt *rapid.T, err, want error) {
	rt.Helper()

	if (want == nil && err != nil) || (want != nil && !errors.Is(err, want)) {
		rt.Fatalf("err=%v want %v", err, want)
	}
}

func describe(m *modelSecret) string {
	if m == nil {
		return "absent"
	}

	return fmt.Sprintf("{version:%d revoked:%t}", m.version, m.revoked)
}
