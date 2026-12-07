package test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/httpapi"
)

func TestHealthAndOpenAPI(t *testing.T) {
	handler, _ := httpapi.NewServer(httpapi.Dependencies{}).Routes()

	srv := httptest.NewServer(handler)

	defer srv.Close()

	response, err := http.Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}

	if response.StatusCode != http.StatusOK || body.Status != "ok" {
		t.Fatalf("health: status %d, body %+v", response.StatusCode, body)
	}

	specResponse, err := http.Get(srv.URL + "/openapi.json")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = specResponse.Body.Close() }()

	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(specResponse.Body).Decode(&spec); err != nil {
		t.Fatal(err)
	}

	if specResponse.StatusCode != http.StatusOK ||
		spec.Paths["/api/health"]["get"].OperationID != "getHealth" {
		t.Fatalf("OpenAPI does not describe health: %+v", spec)
	}
}
