package workos_test

import (
	"testing"

	"go.uber.org/goleak"
)

// The Verifier refreshes the JWKS in a goroutine that must stop with its context, and both
// adapters keep HTTP connections; none may outlive the tests.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
