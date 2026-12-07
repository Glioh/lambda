package test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
)

const testClientID = "client_blackbox"

// fakeWorkOS serves a JWKS for one locally generated RSA key, as WorkOS does.
type fakeWorkOS struct {
	*httptest.Server
	key *rsa.PrivateKey
}

func newFakeWorkOS(t *testing.T) *fakeWorkOS {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	jwks, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "RSA",
		"kid": "key_1",
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /sso/jwks/"+testClientID, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &fakeWorkOS{Server: srv, key: key}
}

func (f *fakeWorkOS) claims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss":       f.URL + "/user_management/" + testClientID,
		"sub":       "user_bearer",
		"sid":       "session_1",
		"client_id": testClientID,
		"iat":       time.Now().Unix(),
		"exp":       time.Now().Add(5 * time.Minute).Unix(),
	}
}

// signToken signs claims as an AuthKit access token with key under the kid fakeWorkOS serves.
func signToken(t *testing.T, claims jwt.MapClaims, key *rsa.PrivateKey) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "key_1"

	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}

	return signed
}

func getUsageWithAuthorization(t *testing.T, srv *httptest.Server, authorization string) int {
	t.Helper()

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		srv.URL+"/api/usage",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}

	_ = response.Body.Close()

	return response.StatusCode
}

func TestWorkOSAccessTokensAuthenticateProtectedRoutes(t *testing.T) {
	workOS := newFakeWorkOS(t)

	verifier, err := workos.NewVerifier(t.Context(), testClientID, workOS.URL, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	srv, countUsers := newAPI(t, verifier)

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	with := func(key string, value any) jwt.MapClaims {
		claims := workOS.claims()
		claims[key] = value

		return claims
	}

	for _, tt := range []struct {
		name          string
		authorization string
	}{
		{"missing header", ""},
		{"wrong issuer", "Bearer " + signToken(t, with("iss", "https://api.workos.com/user_management/"+testClientID), workOS.key)},
		{"wrong client_id", "Bearer " + signToken(t, with("client_id", "client_other"), workOS.key)},
		{"expired", "Bearer " + signToken(t, with("exp", time.Now().Add(-time.Hour).Unix()), workOS.key)},
		{"bad signature", "Bearer " + signToken(t, workOS.claims(), otherKey)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if status := getUsageWithAuthorization(
				t,
				srv,
				tt.authorization,
			); status != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", status)
			}
		})
	}

	if n := countUsers(); n != 0 {
		t.Fatalf("%d Users created by rejected tokens", n)
	}

	if status := getUsageWithAuthorization(
		t,
		srv,
		"Bearer "+signToken(t, workOS.claims(), workOS.key),
	); status != http.StatusOK {
		t.Fatalf("valid token: status %d, want 200", status)
	}

	if n := countUsers(); n != 1 {
		t.Fatalf("%d Users after a valid token, want 1", n)
	}
}
