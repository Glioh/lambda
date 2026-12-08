package telemetry_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

func TestLoggerScope(t *testing.T) {
	var output bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&output, nil))
	ctx := telemetry.WithLogger(t.Context(), logger.With("request_id", "first"))
	telemetry.Logger(ctx).InfoContext(ctx, "test")

	if !strings.Contains(output.String(), `"request_id":"first"`) {
		t.Fatal(output.String())
	}

	if telemetry.Logger(context.Background()) != slog.Default() {
		t.Fatal("logger leaked into unrelated context")
	}
}
