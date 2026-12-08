package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Glioh/lambda/apps/api/internal/chat"
)

func (s *Server) completeChat(ctx context.Context, in *chatPath) (*huma.StreamResponse, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseID(in.ChatID)
	if err != nil {
		return nil, err
	}

	if s.completions == nil {
		return nil, huma.Error503ServiceUnavailable("Completion provider is unavailable.")
	}

	run, err := s.completions.Prepare(ctx, u, id)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache, no-transform")
		hctx.SetHeader("X-Accel-Buffering", "no")
		writer := hctx.BodyWriter()

		emit := func(e chat.Event) bool {
			name := ""

			var data []byte

			switch e.Kind {
			case "thinking", "compacting":
				name = "event: status\n"
				data, _ = json.Marshal(map[string]string{"status": e.Kind})
			case "token":
				data, _ = json.Marshal(map[string]string{"token": e.Text})
			case "error":
				name = "event: error\n"
				data, _ = json.Marshal(map[string]string{"error": e.Text, "code": e.Code, "outcome": e.Outcome})
			case "completion":
				name = "event: completion\n"
				data, _ = json.Marshal(map[string]string{"outcome": e.Outcome})
			case "done":
				data = []byte("[DONE]")
			}

			if _, err := fmt.Fprintf(writer, "%sdata: %s\n\n", name, data); err != nil {
				return false
			}

			if flusher, ok := writer.(http.Flusher); ok {
				flusher.Flush()
			}

			return true
		}
		if err := run(ctx, emit); err != nil {
			s.logger.ErrorContext(ctx, "Completion persistence failed", "error", err)
			emit(
				chat.Event{
					Kind: "error",
					Code: "persistence_unconfirmed",
					Text: "Saving could not be confirmed. Copy this answer before leaving the Chat.",
				},
			)
			emit(chat.Event{Kind: "done"})
		}
	}}, nil
}
