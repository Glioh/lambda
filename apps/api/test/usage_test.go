package test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// headerAuthenticator trusts X-Test-User; it exists only in tests.
type headerAuthenticator struct{}

func (headerAuthenticator) Authenticate(r *http.Request) (auth.Principal, error) {
	switch id := r.Header.Get("X-Test-User"); id {
	case "":
		return auth.Principal{}, auth.ErrUnauthenticated
	case "broken":
		return auth.Principal{}, errors.New("identity provider unavailable")
	default:
		return auth.Principal{WorkOSUserID: id}, nil
	}
}

// linkedDirectory reports every WorkOS external_id sync as done.
type linkedDirectory struct{}

func (linkedDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

func newAPI(t *testing.T, authenticator httpapi.Authenticator) (*httptest.Server, func() int) {
	t.Helper()
	pool := databasetest.New(t)
	handler, _ := httpapi.NewServer(httpapi.Dependencies{
		Authenticator: authenticator,
		Users:         user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:         usage.NewService(pool),
		Logger:        slog.New(slog.DiscardHandler),
	}).Routes()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	countUsers := func() int {
		var n int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n
	}

	return srv, countUsers
}

func getUsage(t *testing.T, srv *httptest.Server, workosUserID string) (int, httpapi.Usage) {
	t.Helper()

	status, body, err := fetchUsage(t.Context(), srv, workosUserID)
	if err != nil {
		t.Fatal(err)
	}

	return status, body
}

// fetchUsage does not fail the test itself, so goroutines may call it.
func fetchUsage(
	ctx context.Context,
	srv *httptest.Server,
	workosUserID string,
) (int, httpapi.Usage, error) {
	var body httpapi.Usage

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/usage", nil)
	if err != nil {
		return 0, body, err
	}

	if workosUserID != "" {
		request.Header.Set("X-Test-User", workosUserID)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, body, err
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusOK {
		err = json.NewDecoder(response.Body).Decode(&body)
	}

	return response.StatusCode, body, err
}

func TestProtectedRouteRejectsUnauthenticatedCallers(t *testing.T) {
	srv, countUsers := newAPI(t, headerAuthenticator{})
	if status, _ := getUsage(t, srv, ""); status != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", status)
	}

	if n := countUsers(); n != 0 {
		t.Fatalf("%d Users created for an unauthenticated request", n)
	}
}

func TestAuthenticatorFailureIsAServerError(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})
	if status, _ := getUsage(t, srv, "broken"); status != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", status)
	}
}

func TestFirstRequestProvisionsAFreeUser(t *testing.T) {
	srv, countUsers := newAPI(t, headerAuthenticator{})
	status, body := getUsage(t, srv, "user_new")
	if status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}

	want := httpapi.Usage{Plan: "free", CreditAllowance: 10, CreditsRemaining: 10}
	if body != want {
		t.Fatalf("usage %+v, want %+v", body, want)
	}

	if n := countUsers(); n != 1 {
		t.Fatalf("%d Users, want 1", n)
	}
}

func TestConcurrentFirstRequestsProvisionOneUser(t *testing.T) {
	srv, countUsers := newAPI(t, headerAuthenticator{})

	const callers = 16

	statuses := make([]int, callers)
	errs := make([]error, callers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start

			statuses[i], _, errs[i] = fetchUsage(t.Context(), srv, "user_racing")
		})
	}

	close(start)
	wg.Wait()

	for i, status := range statuses {
		if errs[i] != nil {
			t.Fatalf("request %d: %v", i, errs[i])
		}

		if status != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i, status)
		}
	}

	if n := countUsers(); n != 1 {
		t.Fatalf("%d Users, want 1", n)
	}
}
