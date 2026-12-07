package test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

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

type linkedDirectory struct{}

func (linkedDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

func newAPI(t *testing.T, authenticator httpapi.Authenticator) (*httptest.Server, func() int) {
	t.Helper()
	pool := databasetest.New(t)
	srv := newAPIOn(t, pool, authenticator)

	countUsers := func() int {
		var n int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n
	}

	return srv, countUsers
}

func newAPIOn(t *testing.T, pool *pgxpool.Pool, authenticator httpapi.Authenticator) *httptest.Server {
	t.Helper()

	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	handler, api := httpapi.NewServer(httpapi.Dependencies{
		Authenticator: authenticator,
		Users:         user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:         credits,
		Projects:      projects,
		Chats:         chat.NewService(pool, projects, credits),
		Logger:        slog.New(slog.DiscardHandler),
	}).Routes()
	srv := httptest.NewServer(declaredStatusesOnly(t, handler, api))
	t.Cleanup(srv.Close)

	return srv
}

func declaredStatusesOnly(t *testing.T, next http.Handler, api huma.API) http.Handler {
	t.Helper()

	operations := http.NewServeMux()

	for path, item := range api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodPut: item.Put,
			http.MethodPatch: item.Patch, http.MethodDelete: item.Delete,
		} {
			if op != nil {
				operations.Handle(method+" "+path, declaredOperation{op})
			}
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)

		found, pattern := operations.Handler(r)

		op, ok := found.(declaredOperation)
		if !ok {
			t.Errorf("%s %s has no OpenAPI operation", r.Method, r.URL.Path)
			return
		}

		if op.Responses[strconv.Itoa(recorder.status)] == nil && op.Responses["default"] == nil {
			t.Errorf("%s answered %d, which its OpenAPI operation does not declare", pattern, recorder.status)
		}
	})
}

type declaredOperation struct{ *huma.Operation }

func (declaredOperation) ServeHTTP(http.ResponseWriter, *http.Request) {}

type statusRecorder struct {
	http.ResponseWriter

	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func getUsage(t *testing.T, srv *httptest.Server, workosUserID string) (int, httpapi.Usage) {
	t.Helper()

	status, body, err := fetchUsage(t.Context(), srv, workosUserID)
	if err != nil {
		t.Fatal(err)
	}

	return status, body
}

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
