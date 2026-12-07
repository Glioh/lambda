package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

func TestFailureHidesUnexpectedErrorsButLogsThem(t *testing.T) {
	var logs bytes.Buffer

	s := &Server{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	internal := errors.New(
		`send message: ERROR: relation "messages" does not exist (host=db.internal password=hunter2)`,
	)

	body, err := json.Marshal(s.failure(t.Context(), fmt.Errorf("wrapped: %w", internal)))
	if err != nil {
		t.Fatal(err)
	}

	for _, secret := range []string{"relation", "db.internal", "hunter2", "send message"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("500 body %s reveals %q", body, secret)
		}
	}

	if !strings.Contains(logs.String(), "does not exist") {
		t.Fatalf("log %q lost the cause", logs.String())
	}
}

func TestFailureMapsWrappedDomainErrorsToTheirProblems(t *testing.T) {
	s := &Server{logger: slog.New(slog.DiscardHandler)}

	for _, tt := range []struct {
		err    error
		status int
		typ    string
	}{
		{fmt.Errorf("send message: %w", usage.ErrCreditsExhausted), http.StatusTooManyRequests, ProblemCreditsExhausted},
		{fmt.Errorf("retry message: %w", chat.ErrRequestKeyReused), http.StatusUnprocessableEntity, ProblemIdempotencyMismatch},
		{fmt.Errorf("send message: %w", chat.ErrRequestInProgress), http.StatusConflict, ProblemRequestInProgress},
		{fmt.Errorf("send message: %w", chat.ErrInvalidRequestKey), http.StatusBadRequest, ""},
		{fmt.Errorf("get chat: %w", chat.ErrNotFound), http.StatusNotFound, ""},
		{fmt.Errorf("edit message: %w", chat.ErrNotEditable), http.StatusBadRequest, ""},
	} {
		problem, ok := errors.AsType[*huma.ErrorModel](s.failure(t.Context(), tt.err))
		if !ok || problem.Status != tt.status || problem.Type != tt.typ {
			t.Errorf("failure(%v) = %+v, want status %d and type %q", tt.err, problem, tt.status, tt.typ)
		}
	}
}
