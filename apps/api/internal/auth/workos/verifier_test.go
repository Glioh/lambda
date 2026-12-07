package workos_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/goleak"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
)

const clientID = "client_test"

// jwksServer serves signingKey as kid key_1 while available is true, and 503 otherwise.
func jwksServer(tb testing.TB, signingKey *rsa.PrivateKey, available *atomic.Bool) *httptest.Server {
	tb.Helper()

	jwks, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "RSA",
		"kid": "key_1",
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(signingKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(signingKey.E)).Bytes()),
	}}})
	if err != nil {
		tb.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sso/jwks/"+clientID {
			http.NotFound(w, r)
			return
		}

		if !available.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		_, _ = w.Write(jwks)
	}))
	tb.Cleanup(srv.Close)

	return srv
}

// newVerifier returns a Verifier for a fake WorkOS at baseURL, which publishes the public
// half of signingKey.
func newVerifier(
	tb testing.TB,
	available bool,
) (v *workos.Verifier, baseURL string, signingKey *rsa.PrivateKey) {
	tb.Helper()

	signingKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatal(err)
	}

	flag := &atomic.Bool{}
	flag.Store(available)
	srv := jwksServer(tb, signingKey, flag)

	v, err = workos.NewVerifier(tb.Context(), clientID, srv.URL, slog.New(slog.DiscardHandler))
	if err != nil {
		tb.Fatal(err)
	}

	return v, srv.URL, signingKey
}

func validClaims(baseURL string) jwt.MapClaims {
	return jwt.MapClaims{
		"iss":       baseURL + "/user_management/" + clientID,
		"sub":       "user_01",
		"sid":       "session_01",
		"client_id": clientID,
		"exp":       time.Now().Add(time.Minute).Unix(),
	}
}

func sign(
	t *testing.T,
	method jwt.SigningMethod,
	claims jwt.MapClaims,
	kid string,
	key any,
) string {
	t.Helper()

	token := jwt.NewWithClaims(method, claims)
	if kid != "" {
		token.Header["kid"] = kid
	}

	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}

	return signed
}

func authenticate(v *workos.Verifier, authorization string) (auth.Principal, error) {
	r := httptest.NewRequest(http.MethodGet, "/api/usage", nil)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}

	return v.Authenticate(r)
}

func TestVerifierAcceptsAValidAccessToken(t *testing.T) {
	v, baseURL, signingKey := newVerifier(t, true)
	token := sign(t, jwt.SigningMethodRS256, validClaims(baseURL), "key_1", signingKey)
	for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
		principal, err := authenticate(v, scheme+" "+token)
		if err != nil {
			t.Fatalf("%s: %v", scheme, err)
		}

		if principal.WorkOSUserID != "user_01" {
			t.Fatalf("%s: principal %+v, want user_01", scheme, principal)
		}
	}
}

func TestVerifierToleratesSmallClockSkew(t *testing.T) {
	v, baseURL, signingKey := newVerifier(t, true)

	claims := validClaims(baseURL)
	claims["exp"] = time.Now().Add(-10 * time.Second).Unix()
	if _, err := authenticate(
		v,
		"Bearer "+sign(t, jwt.SigningMethodRS256, claims, "key_1", signingKey),
	); err != nil {
		t.Fatalf("token 10s past exp rejected: %v", err)
	}
}

func TestVerifierRejectsInvalidCredentials(t *testing.T) {
	v, baseURL, signingKey := newVerifier(t, true)

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	valid := sign(t, jwt.SigningMethodRS256, validClaims(baseURL), "key_1", signingKey)

	with := func(key string, value any) jwt.MapClaims {
		claims := validClaims(baseURL)
		if value == nil {
			delete(claims, key)
		} else {
			claims[key] = value
		}

		return claims
	}
	rs256 := func(claims jwt.MapClaims) string {
		return "Bearer " + sign(t, jwt.SigningMethodRS256, claims, "key_1", signingKey)
	}
	for _, tt := range []struct {
		name, authorization string
	}{
		{"missing header", ""},
		{"other scheme", "Basic " + valid},
		{"no token", "Bearer "},
		{"scheme only", "Bearer"},
		{"extra field", "Bearer " + valid + " extra"},
		{"malformed token", "Bearer not.a.jwt"},
		{"bad signature", "Bearer " + sign(t, jwt.SigningMethodRS256, validClaims(baseURL), "key_1", otherKey)},
		{"unknown kid", "Bearer " + sign(t, jwt.SigningMethodRS256, validClaims(baseURL), "key_unknown", otherKey)},
		{"HS256", "Bearer " + sign(t, jwt.SigningMethodHS256, validClaims(baseURL), "key_1", []byte("secret"))},
		{"alg none", "Bearer " + sign(t, jwt.SigningMethodNone, validClaims(baseURL), "key_1", jwt.UnsafeAllowNoneSignatureType)},
		{"wrong issuer", rs256(with("iss", "https://api.workos.com/user_management/"+clientID))},
		{"issuer prefix", rs256(with("iss", baseURL+"/user_management/"+clientID+"x"))},
		{"no issuer", rs256(with("iss", nil))},
		{"expired", rs256(with("exp", time.Now().Add(-time.Minute).Unix()))},
		{"no exp", rs256(with("exp", nil))},
		{"not yet valid", rs256(with("nbf", time.Now().Add(time.Hour).Unix()))},
		{"wrong client_id", rs256(with("client_id", "client_other"))},
		{"no client_id", rs256(with("client_id", nil))},
		{"no sub", rs256(with("sub", nil))},
		{"no sid", rs256(with("sid", nil))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := authenticate(
				v,
				tt.authorization,
			); !errors.Is(
				err,
				auth.ErrUnauthenticated,
			) {
				t.Fatalf("error %v, want ErrUnauthenticated", err)
			}
		})
	}
}

func TestVerifierReportsAnUnavailableJWKSAsAServerFailure(t *testing.T) {
	v, baseURL, signingKey := newVerifier(t, false)

	token := sign(t, jwt.SigningMethodRS256, validClaims(baseURL), "key_1", signingKey)
	_, err := authenticate(v, "Bearer "+token)
	if err == nil || errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("error %v, want a non-authentication failure", err)
	}
	// Credentials that never reach the key lookup are still the caller's fault.
	if _, err := authenticate(v, ""); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("missing header: error %v, want ErrUnauthenticated", err)
	}
}

func TestNewVerifierRequiresAClientID(t *testing.T) {
	if _, err := workos.NewVerifier(t.Context(), "", "http://127.0.0.1:1", slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("want an error for an empty client ID")
	}
}

func TestVerifierStopsRefreshingTheJWKSWhenItsContextEnds(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	signingKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	available := &atomic.Bool{}
	available.Store(true)
	srv := jwksServer(t, signingKey, available)

	ctx, cancel := context.WithCancel(t.Context())

	v, err := workos.NewVerifier(ctx, clientID, srv.URL, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	token := sign(t, jwt.SigningMethodRS256, validClaims(srv.URL), "key_1", signingKey)
	if _, err := authenticate(v, "Bearer "+token); err != nil {
		t.Fatal(err)
	}

	cancel()
	// Closing the server also ends the client's keep-alive connection goroutines, so only
	// a refresh goroutine that ignored cancellation can remain.
	srv.Close()
}
