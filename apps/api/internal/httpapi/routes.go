package httpapi

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// Routes registers every operation and returns the router with the Huma API that
// documents it. This is the single place where routes are composed.
func (s *Server) Routes() (http.Handler, huma.API) {
	mux := http.NewServeMux()
	config := huma.DefaultConfig("Lambda API", "0.1.0")
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		bearerScheme: {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	api := humago.New(mux, config)

	huma.Register(api, huma.Operation{
		OperationID: "getHealth",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Check API health",
		Tags:        []string{"health"},
	}, s.getHealth)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "getUsage",
		Method:      http.MethodGet,
		Path:        "/api/usage",
		Summary:     "Get the caller's Credits in the current Usage Window",
		Tags:        []string{"usage"},
	}), s.getUsage)

	return mux, api
}
