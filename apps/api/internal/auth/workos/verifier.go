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
	clockLeeway      = 30 * time.Second
	jwksTimeout      = 10 * time.Second
	keyLookupTimeout = 5 * time.Second
)

var errJWKSUnavailable = errors.New("WorkOS JWKS unavailable")

// Verifier authenticates requests carrying an AuthKit access token as a Bearer token.
type Verifier struct {
	ownerID  string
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
	return NewRestrictedVerifier(ctx, clientID, baseURL, logger, "")
}

// NewRestrictedVerifier checks the signed subject before any Lambda User is provisioned.
// An empty ownerID retains the ordinary multi-user behavior.
func NewRestrictedVerifier(
	ctx context.Context,
	clientID, baseURL string,
	logger *slog.Logger,
	ownerID string,
) (*Verifier, error) {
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
					return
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
		ownerID:  ownerID,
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

	if v.ownerID != "" && claims.Subject != v.ownerID {
		return auth.Principal{}, auth.ErrUnauthenticated
	}

	return auth.Principal{WorkOSUserID: claims.Subject}, nil
}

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

type jwksTransport struct {
	failing *atomic.Bool
}

func (t jwksTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
	if errors.Is(err, context.Canceled) {
		return nil, err
	}

	t.failing.Store(err != nil || response.StatusCode != http.StatusOK)

	return response, err
}
