package workos_test

import (
	"errors"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Glioh/lambda/apps/api/internal/auth"
)

// boundarySlack is how close to the exp and nbf limits a generated time may land before
// the outcome depends on when the test runs; such inputs are skipped.
const boundarySlack = 2

// FuzzVerifierClaims signs arbitrary claims with the real key and checks that Authenticate
// accepts exactly the tokens WorkOS issues to this application: exact issuer and client_id,
// a non-empty sub and sid, an exp no more than the 30s leeway in the past, and no nbf more
// than 30s in the future. An empty string generates a missing claim.
func FuzzVerifierClaims(f *testing.F) {
	v, baseURL, signingKey := newVerifier(f, true)
	issuer := baseURL + "/user_management/" + clientID

	f.Add(issuer, "user_01", "session_01", clientID, int64(60), true, int64(0), false)
	f.Add(issuer, "user_01", "session_01", clientID, int64(-10), true, int64(10), true)
	f.Add(issuer, "user_01", "session_01", clientID, int64(-3600), true, int64(0), false)
	f.Add(issuer, "user_01", "session_01", clientID, int64(60), false, int64(0), false)
	f.Add(issuer, "user_01", "session_01", clientID, int64(60), true, int64(3600), true)
	f.Add(issuer+"/", "user_01", "session_01", clientID, int64(60), true, int64(0), false)
	f.Add("https://api.workos.com/user_management/"+clientID, "u", "s", clientID, int64(60), true, int64(0), false)
	f.Add(issuer, "", "session_01", clientID, int64(60), true, int64(0), false)
	f.Add(issuer, "user_01", "", clientID, int64(60), true, int64(0), false)
	f.Add(issuer, "user_01", "session_01", "client_other", int64(60), true, int64(0), false)

	f.Fuzz(func(
		t *testing.T,
		iss, sub, sid, tokenClientID string,
		expIn int64, hasExp bool,
		nbfIn int64, hasNbf bool,
	) {
		const leeway, limit = 30, 1 << 40 // limit keeps now+offset far from overflow.
		if expIn < -limit || expIn > limit || nbfIn < -limit || nbfIn > limit ||
			hasExp && abs(expIn+leeway) <= boundarySlack ||
			hasNbf && abs(nbfIn-leeway) <= boundarySlack {
			return
		}

		now := time.Now().Unix()
		claims := jwt.MapClaims{}

		for name, value := range map[string]string{"iss": iss, "sub": sub, "sid": sid, "client_id": tokenClientID} {
			if value != "" {
				claims[name] = value
			}
		}

		if hasExp {
			claims["exp"] = now + expIn
		}

		if hasNbf {
			claims["nbf"] = now + nbfIn
		}

		principal, err := authenticate(v, "Bearer "+sign(t, jwt.SigningMethodRS256, claims, "key_1", signingKey))

		want := iss == issuer && tokenClientID == clientID && sub != "" && sid != "" &&
			hasExp && expIn > -leeway && (!hasNbf || nbfIn <= leeway)
		switch {
		case want && err != nil:
			t.Fatalf("valid claims %v rejected: %v", claims, err)
		case !want && err == nil:
			t.Fatalf("invalid claims %v accepted as %+v", claims, principal)
		case err != nil && !errors.Is(err, auth.ErrUnauthenticated):
			t.Fatalf("claims %v: error %v, want ErrUnauthenticated", claims, err)
		case err == nil && utf8.ValidString(sub) && principal.WorkOSUserID != sub:
			t.Fatalf("principal %+v, want WorkOS user %q", principal, sub)
		}
	})
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}

	return n
}
