package config

import (
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
)

// FuzzLoad checks Load against the configuration rules for arbitrary environments:
// required values cannot be omitted, API_* overrides its fallback, a host may not carry the
// brackets JoinHostPort adds, and a port is accepted only as a plain decimal number from 1
// to 65535, which Address then holds without leading zeros.
func FuzzLoad(f *testing.F) {
	f.Add("", "", "", "", "", "postgresql://localhost/lambda", "client_1", "sk_test_1")
	f.Add("::1", "ignored", "4200", "invalid", "debug", "postgresql://db/lambda", "client_1", "sk_test_1")
	f.Add("", "0.0.0.0", "", "0080", "WARN+2", "db", "c", "k")
	f.Add("", "", "65536", "", "", "db", "c", "k")
	f.Add("", "", "-1", "", "", "db", "c", "k")
	f.Add("", "", " 80", "", "", "db", "c", "k")
	f.Add("", "", "+80", "", "", "db", "c", "k")
	f.Add("[::1]", "", "", "", "", "db", "c", "k")
	f.Add("", "", "", "", "noisy", "db", "c", "k")
	f.Add("", "", "", "", "", "", "c", "k")
	f.Add("", "", "", "", "", "db", "", "k")
	f.Add("", "", "", "", "", "db", "c", "")

	f.Fuzz(func(t *testing.T, apiHost, host, apiPort, port, logLevel, databaseURL, clientID, apiKey string) {
		env := map[string]string{
			"API_HOST":         apiHost,
			"HOST":             host,
			"API_PORT":         apiPort,
			"PORT":             port,
			"LOG_LEVEL":        logLevel,
			"DATABASE_URL":     databaseURL,
			"WORKOS_CLIENT_ID": clientID,
			"WORKOS_API_KEY":   apiKey,
		}
		cfg, err := Load(func(key string) string { return env[key] })

		wantHost := firstSet(apiHost, host, "localhost")
		wantPort, portOK := canonicalPort(firstSet(apiPort, port, "4000"))

		var wantLevel slog.Level

		levelOK := logLevel == "" || wantLevel.UnmarshalText([]byte(logLevel)) == nil
		hostOK := !strings.ContainsAny(wantHost, "[]")
		valid := databaseURL != "" && clientID != "" && apiKey != "" && hostOK && portOK && levelOK

		if !valid {
			if err == nil {
				t.Fatalf("Load accepted an invalid environment %q: %+v", env, cfg)
			}

			return
		}

		if err != nil {
			t.Fatalf("Load rejected a valid environment %q: %v", env, err)
		}

		gotHost, gotPort, err := net.SplitHostPort(cfg.Address)
		if err != nil || gotHost != wantHost || gotPort != wantPort {
			t.Fatalf("Address %q, want host %q and port %q (%v)", cfg.Address, wantHost, wantPort, err)
		}

		if cfg.LogLevel != wantLevel || cfg.DatabaseURL != databaseURL ||
			cfg.WorkOSClientID != clientID || cfg.WorkOSAPIKey != apiKey {
			t.Fatalf("Load(%q) = %+v", env, cfg)
		}
	})
}

// firstSet returns the first non-empty value, mirroring how an unset variable falls back.
func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

// canonicalPort returns p without leading zeros when it is only ASCII digits and its
// value is from 1 to 65535.
func canonicalPort(p string) (string, bool) {
	if p == "" {
		return "", false
	}

	for _, c := range []byte(p) {
		if c < '0' || c > '9' {
			return "", false
		}
	}

	for len(p) > 1 && p[0] == '0' {
		p = p[1:]
	}

	if len(p) > 5 {
		return "", false
	}

	n, _ := strconv.Atoi(p)
	if n < 1 || n > 65535 {
		return "", false
	}

	return p, true
}
