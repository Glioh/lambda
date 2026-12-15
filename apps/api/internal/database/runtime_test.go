package database

import (
	"strings"
	"testing"
)

func TestTrialPasswordValidation(t *testing.T) {
	for _, password := range []string{"", "short", strings.Repeat("a", 65), strings.Repeat("b", 40) + "'"} {
		if err := ProvisionTrialAPI(t.Context(), nil, password); err == nil {
			t.Fatal("accepted invalid credential")
		}
	}
}

func TestTrialVerifierUsesFreshSalt(t *testing.T) {
	password := strings.Repeat("a", 48)

	a, err := scramVerifier(password)
	if err != nil {
		t.Fatal(err)
	}

	b, err := scramVerifier(password)
	if err != nil {
		t.Fatal(err)
	}

	if a == b || strings.Contains(a, password) || !strings.HasPrefix(a, "SCRAM-SHA-256$4096:") {
		t.Fatal("expected distinct SCRAM verifiers")
	}
}
