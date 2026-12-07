// Package auth verifies the caller's external identity and produces the authenticated
// Principal. It does not decide what a caller may do: domains authorize resources, and
// the user domain maps a Principal to the Lambda User.
package auth

import (
	"errors"
	"net/http"
)

// Principal is an authenticated caller as the identity provider knows them.
type Principal struct {
	WorkOSUserID string
}

// ErrUnauthenticated reports missing, invalid, or expired credentials.
var ErrUnauthenticated = errors.New("not authenticated")

// Unconfigured rejects every request. cmd/api uses it until WorkOS token verification
// replaces it (GO-05), so protected routes fail closed.
type Unconfigured struct{}

func (Unconfigured) Authenticate(*http.Request) (Principal, error) {
	return Principal{}, ErrUnauthenticated
}
