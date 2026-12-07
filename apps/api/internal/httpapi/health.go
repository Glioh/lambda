package httpapi

import "context"

type Health struct {
	Status string `json:"status" enum:"ok"`
}

type HealthOutput struct {
	Body Health
}

func (s *Server) getHealth(context.Context, *struct{}) (*HealthOutput, error) {
	return &HealthOutput{Body: Health{Status: "ok"}}, nil
}
