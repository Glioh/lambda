package database_test

import (
	"testing"

	"go.uber.org/goleak"
)

// Pools, and the database/sql handle goose migrates through, run background goroutines
// that must stop when they are closed.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
