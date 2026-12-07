// Package auth verifies the caller's external identity and produces the authenticated
// Principal. It does not decide what a caller may do: domains authorize resources, and
// the user domain maps a Principal to the Lambda User. The concrete identity provider
// lives in auth/workos.
package auth

import (
	"errors"
	"fmt"
)

// Principal is an authenticated caller as the identity provider knows them.
type Principal struct {
	WorkOSUserID string
}

// ErrUnauthenticated reports missing, invalid, or expired credentials.
var ErrUnauthenticated = errors.New("not authenticated")

// ExternalIDConflictError reports that WorkOS refuses to hold the Lambda User UUID as the
// WorkOS user's external_id: the WorkOS user already has ExternalID, or ExternalID is
// already taken by another WorkOS user. It is an identity mismatch for a person to
// investigate, not a transient failure.
type ExternalIDConflictError struct {
	WorkOSUserID string
	ExternalID   string
}

func (e *ExternalIDConflictError) Error() string {
	return fmt.Sprintf(
		"WorkOS external_id conflict for WorkOS user %s: %q",
		e.WorkOSUserID,
		e.ExternalID,
	)
}
