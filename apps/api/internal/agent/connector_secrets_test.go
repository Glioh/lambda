package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/secrets"
)

// testSecrets is a secrets owner with a random single-KEK ring.
func testSecrets(t *testing.T, pool *pgxpool.Pool) *secrets.Service {
	t.Helper()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	ring, err := secrets.NewKeyring("test", map[string][]byte{"test": key})
	if err != nil {
		t.Fatal(err)
	}

	return secrets.NewService(pool, ring, slog.New(slog.DiscardHandler))
}

// deniedCredentials resolves nothing; for tests that never reach resolution.
type deniedCredentials struct{}

func (deniedCredentials) Resolve(context.Context, secrets.Grant) (secrets.Value, error) {
	return secrets.Value{}, secrets.ErrDenied
}

func putToken(t *testing.T, store *secrets.Service, userID uuid.UUID, token string) {
	t.Helper()

	if _, err := store.Put(t.Context(), userID, secrets.PurposeGitHubMCP, token); err != nil {
		t.Fatal(err)
	}
}

func fakeExecutable(t *testing.T) (string, string) {
	t.Helper()

	executable := filepath.Join(t.TempDir(), "github-mcp-server")
	content := []byte("not a real server")

	if err := os.WriteFile(executable, content, 0o600); err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256(content)

	return executable, hex.EncodeToString(digest[:])
}

// The pinned connector's child environment is exactly the token resolved for the persisted run's
// owning User; a run of another User, a revoked secret or an ended run launches nothing.
func TestPinnedGitHubConnectorResolvesTheOwningUsersToken(t *testing.T) {
	f := newBoundaryFixture(t)
	store := testSecrets(t, f.pool)
	executable, digest := fakeExecutable(t)

	connector, err := newPinnedGitHubMCP(store, executable, digest)
	if err != nil {
		t.Fatal(err)
	}

	owner, run, _, _, _ := f.start(t, "secret-owner")
	other, otherRun, _, _, _ := f.start(t, "secret-other")
	ownerToken, otherToken := "github_pat_owner_canary_"+uuid.NewString(), "github_pat_other_canary_"+uuid.NewString()

	putToken(t, store, owner.ID, ownerToken)
	putToken(t, store, other.ID, otherToken)

	scope := runScope{userID: owner.ID, runID: run.ID}

	command, err := connector.launch(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(command.Env, []string{githubMCPSecretEnv + "=" + ownerToken}) {
		t.Fatalf("child environment names=%v, want only the owner's token", envNames(command.Env))
	}

	otherCommand, err := connector.launch(t.Context(), runScope{userID: other.ID, runID: otherRun.ID})
	if err != nil || !reflect.DeepEqual(otherCommand.Env, []string{githubMCPSecretEnv + "=" + otherToken}) {
		t.Fatalf("the other User's run did not receive only its own token: err=%v", err)
	}

	canaries := []string{ownerToken, otherToken}
	denied := map[string]runScope{
		"foreign_run":  {userID: owner.ID, runID: otherRun.ID},
		"foreign_user": {userID: other.ID, runID: run.ID},
		"no_run":       {userID: owner.ID},
		"unknown_run":  {userID: owner.ID, runID: uuid.New()},
	}

	for name, scope := range denied {
		if command, err := connector.launch(t.Context(), scope); err == nil || command != nil {
			t.Errorf("%s: launched", name)
		} else {
			assertNoCanary(t, name, err.Error(), canaries)
		}
	}

	if _, err := store.Revoke(t.Context(), owner.ID, secrets.PurposeGitHubMCP); err != nil {
		t.Fatal(err)
	}

	if _, err := connector.launch(t.Context(), scope); err == nil {
		t.Fatal("launched with a revoked token")
	}

	putToken(t, store, owner.ID, ownerToken)

	if _, err := f.runs.Cancel(t.Context(), owner, run.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := connector.launch(t.Context(), scope); err == nil {
		t.Fatal("launched for a cancelled run")
	}

	rows := f.agentRows(t)
	assertNoCanary(t, "agent rows", rows, canaries)
}

func assertNoCanary(t *testing.T, where, text string, canaries []string) {
	t.Helper()

	for _, canary := range canaries {
		if strings.Contains(text, canary) {
			t.Errorf("%s contains a credential canary", where)
		}
	}
}

// agentRows concatenates every text-castable agent and secret row so a canary scan covers them.
func (f boundaryFixture) agentRows(t *testing.T) string {
	t.Helper()

	var b strings.Builder

	for _, table := range []string{
		"agent_runs", "agent_attempts", "agent_tool_executions", "agent_nested_calls",
		"user_secrets", "secret_access_events",
	} {
		var text string
		if err := f.pool.QueryRow(
			t.Context(), `SELECT coalesce(string_agg(t::text, E'\n'), '') FROM `+table+` t`,
		).Scan(&text); err != nil {
			t.Fatalf("%s: %v", table, err)
		}

		b.WriteString(text)
	}

	return b.String()
}
