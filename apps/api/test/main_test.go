package test

import (
	"testing"

	"go.uber.org/goleak"
)

// These tests run the whole API: HTTP servers, database pools and the WorkOS verifier's
// JWKS refresh. Every goroutine they start must be gone when they finish.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
