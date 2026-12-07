// Package workos is Lambda's WorkOS AuthKit adapter: it verifies AuthKit access tokens
// locally against WorkOS's JWKS and keeps the WorkOS user's external_id pointed at the
// Lambda User (ADR 0005, #80).
package workos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"

	"github.com/Glioh/lambda/apps/api/internal/auth"
)

// BaseURL is the WorkOS API origin. It issues AuthKit tokens and serves their JWKS.
const BaseURL = "https://api.workos.com"

const (
	// clockLeeway tolerates clock skew between WorkOS and this server.
	clockLeeway = 30 * time.Second
	// jwksTimeout bounds one JWKS fetch, including the one at startup.
	jwksTimeout = 10 * time.Second
	// keyLookupTimeout bounds how long a request may wait on an unknown-kid refresh.
	keyLookupTimeout = 5 * time.Second
)

// errJWKSUnavailable marks a token that could not be checked because the JWKS could not
// be fetched; it is a server failure, not the caller's.
var errJWKSUnavailable = errors.New("WorkOS JWKS unavailable")

// Verifier authenticates requests carrying an AuthKit access token as a Bearer token.
type Verifier struct {
	clientID string
	logger   *slog.Logger
	keys     keyfunc.Keyfunc
	parser   *jwt.Parser
	// jwksFailing is true while the latest JWKS fetch failed. keyfunc reports a key it
	// could not fetch and a kid absent from a fetched set the same way, so this decides
	// which of the two a missing key is.
	jwksFailing *atomic.Bool
}

// NewVerifier fetches the JWKS for clientID from baseURL (BaseURL in production) and
// keeps it fresh until ctx ends. A failed first fetch does not fail construction; requests
// get a server error until a later fetch succeeds.
func NewVerifier(ctx context.Context, clientID, baseURL string, logger *slog.Logger) (*Verifier, error) {
	if clientID == "" {
		return nil, errors.New("workos verifier: empty client ID")
	}

	baseURL = strings.TrimRight(baseURL, "/")
	jwksURL := baseURL + "/sso/jwks/" + clientID
	failing := &atomic.Bool{}

	keys, err := keyfunc.NewDefaultOverrideCtx(ctx, []string{jwksURL}, keyfunc.Override{
		Client: &http.Client{
			Timeout:   jwksTimeout,
			Transport: jwksTransport{failing: failing},
		},
		HTTPTimeout:      jwksTimeout,
		RateLimitWaitMax: keyLookupTimeout,
		RefreshErrorHandlerFunc: func(u string) func(context.Context, error) {
			return func(ctx context.Context, err error) {
				if errors.Is(err, context.Canceled) {
					return // The request that triggered the refresh went away.
				}

				failing.Store(true)
				logger.WarnContext(ctx, "Fetching the WorkOS JWKS failed", "url", u, "error", err)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("workos verifier: %w", err)
	}

	return &Verifier{
		clientID: clientID,
		logger:   logger,
		keys:     keys,
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
			jwt.WithIssuer(baseURL+"/user_management/"+clientID),
			jwt.WithExpirationRequired(),
			jwt.WithLeeway(clockLeeway),
		),
		jwksFailing: failing,
	}, nil
}

// accessTokenClaims are the AuthKit access token claims Lambda checks.
type accessTokenClaims struct {
	jwt.RegisteredClaims
	ClientID  string `json:"client_id"`
	SessionID string `json:"sid"`
}

// Authenticate implements httpapi.Authenticator. Missing, malformed, or invalid tokens
// return auth.ErrUnauthenticated; an unreachable JWKS returns another error.
func (v *Verifier) Authenticate(r *http.Request) (auth.Principal, error) {
	token, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		return auth.Principal{}, auth.ErrUnauthenticated
	}

	ctx, cancel := context.WithTimeout(r.Context(), keyLookupTimeout)
	defer cancel()

	var claims accessTokenClaims

	_, err := v.parser.ParseWithClaims(token, &claims, v.keyfunc(ctx))
	if errors.Is(err, errJWKSUnavailable) {
		return auth.Principal{}, err
	}

	if err == nil {
		err = v.checkSession(claims)
	}

	if err != nil {
		v.logger.DebugContext(r.Context(), "Rejected WorkOS access token", "reason", err)
		return auth.Principal{}, fmt.Errorf("%w: %w", auth.ErrUnauthenticated, err)
	}

	return auth.Principal{WorkOSUserID: claims.Subject}, nil
}

// keyfunc returns the token's signing key, reporting errJWKSUnavailable when the key is
// missing while the JWKS cannot be fetched.
func (v *Verifier) keyfunc(ctx context.Context) jwt.Keyfunc {
	lookup := v.keys.KeyfuncCtx(ctx)

	return func(token *jwt.Token) (any, error) {
		key, err := lookup(token)
		if err != nil && v.jwksFailing.Load() {
			return nil, fmt.Errorf("%w: %w", errJWKSUnavailable, err)
		}

		return key, err
	}
}

func (v *Verifier) checkSession(claims accessTokenClaims) error {
	switch {
	case claims.ClientID != v.clientID:
		return fmt.Errorf("token client_id %q is not this application", claims.ClientID)
	case claims.Subject == "":
		return errors.New("token has no sub")
	case claims.SessionID == "":
		return errors.New("token has no sid")
	}

	return nil
}

func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" ||
		strings.ContainsAny(token, " \t") {
		return "", false
	}

	return token, true
}

// jwksTransport records whether the latest JWKS response arrived. Undecodable bodies
// are recorded by the refresh error handler, which runs after this.
type jwksTransport struct {
	failing *atomic.Bool
}

func (t jwksTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
	if errors.Is(err, context.Canceled) {
		// The caller gave up (for example a client disconnect); WorkOS's health is unknown.
		return nil, err
	}

	t.failing.Store(err != nil || response.StatusCode != http.StatusOK)

	return response, err
}
