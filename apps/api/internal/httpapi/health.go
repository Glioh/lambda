package httpapi

import "context"

// Health is the GET /api/health response body. Huma names its OpenAPI schema after
// this type, so renaming it changes the public contract and the generated client.
type Health struct {
	Status string `json:"status" enum:"ok"`
}

// HealthOutput is the Huma output for GET /api/health; Body is the JSON response.
type HealthOutput struct {
	Body Health
}

func (*Server) getHealth(context.Context, *struct{}) (*HealthOutput, error) {
	return &HealthOutput{Body: Health{Status: "ok"}}, nil
}
