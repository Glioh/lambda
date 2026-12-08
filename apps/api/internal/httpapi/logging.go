package httpapi

import (
	"log/slog"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

func (s *Server) logRequest(ctx huma.Context, next func(huma.Context)) {
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}

	requestID := uuid.NewString()
	logger = logger.With("request_id", requestID, "method", ctx.Method(), "operation", ctx.Operation().OperationID)
	ctx.SetHeader("X-Request-ID", requestID)

	start := time.Now()

	next(huma.WithContext(ctx, telemetry.WithLogger(ctx.Context(), logger)))
	logger.InfoContext(ctx.Context(), "Request finished", "latency_ms", time.Since(start).Milliseconds())
}
