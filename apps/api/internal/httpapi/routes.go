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
	api := humago.New(mux, huma.DefaultConfig("Lambda API", "0.1.0"))
	huma.Register(api, huma.Operation{
		OperationID: "getHealth",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Check API health",
		Tags:        []string{"health"},
	}, s.getHealth)
	return mux, api
}
