package config

import "testing"

func TestR2Configuration(t *testing.T) {
	for _, tt := range []struct {
		origins string
		valid   bool
	}{
		{"", true}, {"http://localhost:3000", true}, {"https://app.example.com,https://staging.example.com", true}, {"*", false}, {"https://*.example.com", false}, {"https://example.com/path", false}, {"https://user:password@example.com", false}, {"https://example.com,", false},
	} {
		t.Run(tt.origins, func(t *testing.T) {
			env := map[string]string{
				"R2_ACCOUNT_ID":        "account123",
				"R2_ACCESS_KEY_ID":     "test",
				"R2_SECRET_ACCESS_KEY": "test",
				"R2_BUCKET_NAME":       "bucket",
				"R2_ALLOWED_ORIGINS":   tt.origins,
			}
			cfg, err := LoadR2(func(key string) string { return env[key] })
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v error=%v", tt.valid, err)
			}

			if err == nil && len(cfg.Origins) == 0 {
				t.Fatal("origin list is empty")
			}
		})
	}

	if _, err := LoadR2(func(key string) string {
		if key == "R2_ACCOUNT_ID" {
			return "account"
		}

		return ""
	}); err == nil {
		t.Fatal("partial credentials accepted")
	}
}
