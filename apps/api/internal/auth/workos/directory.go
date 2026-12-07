package workos

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	workossdk "github.com/workos/workos-go/v10"

	"github.com/Glioh/lambda/apps/api/internal/auth"
)

// directoryHTTPTimeout is a backstop; callers bound each call with their context.
const directoryHTTPTimeout = 10 * time.Second

// Directory writes Lambda User UUIDs to WorkOS users' external_id through the WorkOS
// User Management API.
type Directory struct {
	users *workossdk.UserManagementService
}

// NewDirectory builds a Directory for the WorkOS API at baseURL (BaseURL in production).
// SDK retries are disabled: a failed sync is retried on the User's next request, and the
// caller's deadline must hold.
func NewDirectory(apiKey, baseURL string) *Directory {
	client := workossdk.NewClient(apiKey,
		workossdk.WithBaseURL(baseURL),
		workossdk.WithMaxRetries(0),
		workossdk.WithHTTPClient(&http.Client{Timeout: directoryHTTPTimeout}),
	)

	return &Directory{users: client.UserManagement()}
}

// LinkExternalID makes userID the WorkOS user's external_id. It is a no-op when WorkOS
// already holds userID, and never overwrites a different value: that, or WorkOS
// rejecting userID as taken, is an *auth.ExternalIDConflictError. Every other failure
// (network, timeout, rate limit, 5xx) is returned as is, to be retried later.
func (d *Directory) LinkExternalID(
	ctx context.Context,
	workosUserID string,
	userID uuid.UUID,
) error {
	want := userID.String()

	current, err := d.users.Get(ctx, workosUserID)
	if err != nil {
		return fmt.Errorf("get WorkOS user: %w", err)
	}

	switch held := externalID(current); held {
	case want:
		return nil
	case "":
	default:
		return &auth.ExternalIDConflictError{WorkOSUserID: workosUserID, ExternalID: held}
	}

	_, err = d.users.Update(
		ctx,
		workosUserID,
		&workossdk.UserManagementUpdateParams{ExternalID: &want},
	)
	if externalIDTaken(err) {
		return &auth.ExternalIDConflictError{WorkOSUserID: workosUserID, ExternalID: want}
	}

	if err != nil {
		return fmt.Errorf("update WorkOS user external_id: %w", err)
	}

	return nil
}

func externalID(u *workossdk.User) string {
	if u == nil || u.ExternalID == nil {
		return ""
	}

	return *u.ExternalID
}

// externalIDTaken reports whether WorkOS refused the update because the external_id is
// already in use: a 409, or a 422 whose body names external_id.
func externalIDTaken(err error) bool {
	apiErr, ok := errors.AsType[*workossdk.APIError](err)
	if !ok {
		return false
	}

	switch apiErr.StatusCode {
	case http.StatusConflict:
		return true
	case http.StatusUnprocessableEntity:
		return strings.Contains(apiErr.RawBody, "external_id")
	}

	return false
}
