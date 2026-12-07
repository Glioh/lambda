package workos_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
)

// fakeUserManagement stands in for the WorkOS User Management API for one user.
type fakeUserManagement struct {
	mu         sync.Mutex
	externalID any // JSON value of the user's external_id
	getStatus  int // non-zero: GET fails with this status
	putStatus  int // non-zero: PUT fails with this status
	putBody    string
	gets       int
	puts       []string // external_id sent in each PUT
}

func (f *fakeUserManagement) serve(t *testing.T) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		if r.URL.Path != "/user_management/users/user_01" ||
			r.Header.Get("Authorization") != "Bearer sk_test_fake" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")

		switch r.Method {
		case http.MethodGet:
			f.gets++
			if f.getStatus != 0 {
				w.WriteHeader(f.getStatus)
				_, _ = io.WriteString(w, `{"message":"failure"}`)

				return
			}
		case http.MethodPut:
			var body struct {
				ExternalID string `json:"external_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			f.puts = append(f.puts, body.ExternalID)
			if f.putStatus != 0 {
				w.WriteHeader(f.putStatus)
				_, _ = io.WriteString(w, f.putBody)

				return
			}

			f.externalID = body.ExternalID
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"object":      "user",
			"id":          "user_01",
			"email":       "a@example.com",
			"external_id": f.externalID,
		})
	}))
	t.Cleanup(srv.Close)

	return srv
}

func link(t *testing.T, f *fakeUserManagement, userID uuid.UUID) error {
	t.Helper()
	directory := workos.NewDirectory("sk_test_fake", f.serve(t).URL)

	return directory.LinkExternalID(t.Context(), "user_01", userID)
}

func TestLinkExternalIDSetsAnEmptyExternalID(t *testing.T) {
	for name, current := range map[string]any{"null": nil, "empty": ""} {
		t.Run(name, func(t *testing.T) {
			id := uuid.New()
			f := &fakeUserManagement{externalID: current}
			if err := link(t, f, id); err != nil {
				t.Fatal(err)
			}

			if len(f.puts) != 1 || f.puts[0] != id.String() {
				t.Fatalf("PUTs %v, want one with %s", f.puts, id)
			}
		})
	}
}

func TestLinkExternalIDIsANoOpWhenAlreadyLinked(t *testing.T) {
	id := uuid.New()
	f := &fakeUserManagement{externalID: id.String()}
	if err := link(t, f, id); err != nil {
		t.Fatal(err)
	}

	if f.gets != 1 || len(f.puts) != 0 {
		t.Fatalf("%d GETs and PUTs %v, want one GET and no PUT", f.gets, f.puts)
	}
}

func TestLinkExternalIDNeverOverwritesADifferentValue(t *testing.T) {
	f := &fakeUserManagement{externalID: "legacy-id"}

	err := link(t, f, uuid.New())
	conflict, ok := errors.AsType[*auth.ExternalIDConflictError](err)
	if !ok || conflict.ExternalID != "legacy-id" || conflict.WorkOSUserID != "user_01" {
		t.Fatalf("error %v, want a conflict with legacy-id", err)
	}

	if len(f.puts) != 0 {
		t.Fatalf("PUTs %v, want none", f.puts)
	}
}

func TestLinkExternalIDReportsATakenExternalIDAsAConflict(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"409", http.StatusConflict, `{"message":"conflict"}`},
		{"422 about external_id", http.StatusUnprocessableEntity, `{"code":"external_id_conflict","message":"external_id is already in use"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := uuid.New()
			f := &fakeUserManagement{putStatus: tt.status, putBody: tt.body}

			conflict, ok := errors.AsType[*auth.ExternalIDConflictError](link(t, f, id))
			if !ok || conflict.ExternalID != id.String() {
				t.Fatalf("want a conflict for %s, got %v", id, conflict)
			}
		})
	}
}

func TestLinkExternalIDReturnsTransientFailuresAsPlainErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		f    *fakeUserManagement
	}{
		{"GET 500", &fakeUserManagement{getStatus: http.StatusInternalServerError}},
		{"GET 429", &fakeUserManagement{getStatus: http.StatusTooManyRequests}},
		{"PUT 503", &fakeUserManagement{putStatus: http.StatusServiceUnavailable, putBody: `{"message":"down"}`}},
		{"PUT 429", &fakeUserManagement{putStatus: http.StatusTooManyRequests, putBody: `{"message":"slow down"}`}},
		{"PUT 422 about something else", &fakeUserManagement{putStatus: http.StatusUnprocessableEntity, putBody: `{"message":"invalid email"}`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := link(t, tt.f, uuid.New())
			if err == nil {
				t.Fatal("want an error")
			}

			if _, ok := errors.AsType[*auth.ExternalIDConflictError](err); ok {
				t.Fatalf("transient failure reported as a conflict: %v", err)
			}

			if tt.f.gets != 1 || len(tt.f.puts) > 1 {
				t.Fatalf("%d GETs and %d PUTs, want no retries", tt.f.gets, len(tt.f.puts))
			}
		})
	}
}

func TestLinkExternalIDReturnsNetworkFailuresAsPlainErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	err := workos.NewDirectory("sk_test_fake", url).
		LinkExternalID(t.Context(), "user_01", uuid.New())
	if err == nil {
		t.Fatal("want an error")
	}

	if _, ok := errors.AsType[*auth.ExternalIDConflictError](err); ok {
		t.Fatalf("network failure reported as a conflict: %v", err)
	}
}

func TestLinkExternalIDHonoursTheCallerDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // Never answer, so only the caller's deadline ends the call.
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()

	if err := workos.NewDirectory("sk_test_fake", srv.URL).
		LinkExternalID(ctx, "user_01", uuid.New()); err == nil {
		t.Fatal("want a timeout error")
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("LinkExternalID took %s past a 100ms deadline", elapsed)
	}
}
