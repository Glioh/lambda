package workos

import (
	"strings"
	"testing"
)

// FuzzBearerToken checks the Authorization header parser: it accepts only the Bearer
// scheme (any case) followed by one whitespace-free token, and every such token survives
// the round trip.
func FuzzBearerToken(f *testing.F) {
	for _, header := range []string{
		"Bearer a.b.c",
		"bearer a.b.c",
		"Bearer   a.b.c  ",
		"Bearer",
		"Bearer ",
		"Basic a.b.c",
		"Bearer a.b c",
		"Bearer a\tb",
		"Bearer\ta.b.c",
		" Bearer a.b.c",
		"Bearer\u00a0a.b.c",
	} {
		f.Add(header, "eyJhbGciOiJSUzI1NiJ9.e30.c2ln")
	}

	f.Fuzz(func(t *testing.T, header, token string) {
		got, ok := bearerToken(header)
		if ok {
			scheme, rest, _ := strings.Cut(header, " ")
			if !strings.EqualFold(scheme, "Bearer") || got == "" ||
				strings.ContainsAny(got, " \t") || got != strings.TrimSpace(rest) {
				t.Fatalf("bearerToken(%q) = %q, true", header, got)
			}
		} else if got != "" {
			t.Fatalf("bearerToken(%q) rejected the header but returned %q", header, got)
		}

		if token == "" || strings.TrimSpace(token) != token || strings.ContainsAny(token, " \t") {
			return
		}

		if got, ok := bearerToken("Bearer " + token); !ok || got != token {
			t.Fatalf("bearerToken(\"Bearer \"+%q) = %q, %v, want the token back", token, got, ok)
		}
	})
}
