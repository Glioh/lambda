package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestLoadE2B(t *testing.T) {
	for _, tt := range []struct {
		name    string
		env     map[string]string
		enabled bool
		invalid bool
	}{
		{name: "unset is disabled"},
		{name: "key without template is disabled", env: map[string]string{"E2B_API_KEY": "e2b_secret"}},
		{name: "template without key is disabled", env: map[string]string{"E2B_TEMPLATE_ID": "rki5dems9wqfm4r03t7g"}},
		{
			name:    "both enable",
			env:     map[string]string{"E2B_API_KEY": "e2b_secret", "E2B_TEMPLATE_ID": "rki5dems9wqfm4r03t7g"},
			enabled: true,
		},
		{
			name: "bad template", invalid: true,
			env: map[string]string{"E2B_API_KEY": "e2b_secret", "E2B_TEMPLATE_ID": "base/../x"},
		},
		{name: "bad env label", invalid: true, env: map[string]string{"E2B_ENV": "Prod Env"}},
		{
			name: "bad url", invalid: true,
			env: map[string]string{
				"E2B_API_KEY": "e2b_secret", "E2B_TEMPLATE_ID": "base", "E2B_API_URL": "ftp://user@host",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, err := LoadE2B(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.invalid {
				t.Fatalf("LoadE2B() error = %v, want invalid %v", err, tt.invalid)
			}

			if err == nil && e.Enabled() != tt.enabled {
				t.Fatalf("Enabled() = %v, want %v", e.Enabled(), tt.enabled)
			}

			if err == nil && !tt.enabled && e.APIKey != "" {
				t.Fatal("a disabled configuration must not keep the key")
			}

			if strings.Contains(fmt.Sprintf("%v %#v %+v", e, e, e), "e2b_secret") {
				t.Fatal("formatting a configuration leaked the API key")
			}
		})
	}
}
