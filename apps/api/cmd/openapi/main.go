package main

import (
	"encoding/json"
	"log/slog"
	"os"

	"github.com/Glioh/lambda/apps/api/internal/httpapi"
)

func main() {
	_, app := httpapi.NewServer(httpapi.Dependencies{}).Routes()

	data, err := json.MarshalIndent(app.OpenAPI(), "", "  ")
	if err == nil {
		err = os.WriteFile("openapi.json", append(data, '\n'), 0o600)
	}

	if err != nil {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Error("OpenAPI export failed", "error", err)
		os.Exit(1)
	}
}
