package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Authenticator verifies a request's credentials. Production uses WorkOS token
// verification; tests inject their own.
type Authenticator interface {
	Authenticate(*http.Request) (auth.Principal, error)
}

const bearerScheme = "bearer"

type userContextKey struct{}

// protected requires an authenticated caller on op and hands the handler the Lambda
// User, provisioning it on the caller's first request.
func (s *Server) protected(api huma.API, op huma.Operation) huma.Operation {
	op.Security = []map[string][]string{{bearerScheme: {}}}
	op.Errors = append(op.Errors, http.StatusUnauthorized)
	op.Middlewares = append(op.Middlewares, func(ctx huma.Context, next func(huma.Context)) {
		r, _ := humago.Unwrap(ctx)
		principal, err := s.authenticator.Authenticate(r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "Not authenticated.")
			return
		}

		var u user.User
		if err == nil {
			u, err = s.users.Provision(ctx.Context(), principal.WorkOSUserID)
		}

		if err != nil {
			s.logger.ErrorContext(ctx.Context(), "Resolving the request User failed", "error", err)
			_ = huma.WriteErr(api, ctx, http.StatusInternalServerError, "Internal server error.")

			return
		}

		next(huma.WithValue(ctx, userContextKey{}, u))
	})

	return op
}

// requestUser returns the User that protected stored for this request.
func requestUser(ctx context.Context) (user.User, error) {
	u, ok := ctx.Value(userContextKey{}).(user.User)
	if !ok {
		return user.User{}, huma.Error500InternalServerError(
			"Internal server error.",
			errors.New("operation is not protected"),
		)
	}

	return u, nil
}
