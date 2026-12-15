// Package openai implements ai.Model on OpenAI's Chat Completions API, or any
// OpenAI-compatible server such as the mock LLM.
package openai

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"time"

	openaisdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

// BaseURL is OpenAI's production API.
const BaseURL = "https://api.openai.com/v1"

// Model streams responses from one OpenAI model.
type Model struct {
	completions openaisdk.ChatCompletionService
	semantic    openaisdk.Client
	name        string
}

var _ ai.Model = (*Model)(nil)

// NewModel builds a Model for the model called name, served at baseURL (BaseURL in
// production) through client. client should have no Timeout: a stream lasts as long as
// the response, and the caller's context bounds it. NewModel ignores the SDK's OPENAI_*
// environment variables, so configuration comes only from its arguments. SDK retries are
// disabled, so the caller's deadline holds and the caller decides whether a failed
// response is retried.
func NewModel(client *http.Client, apiKey, baseURL, name string) *Model {
	semanticHTTP := *client
	semanticHTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &Model{
		// Explicit options avoid inheriting SDK environment configuration for semantic calls.
		semantic: openaisdk.Client{Options: []option.RequestOption{
			option.WithAPIKey(
				apiKey,
			),
			option.WithBaseURL(baseURL),
			option.WithMaxRetries(0),
			option.WithHTTPClient(&semanticHTTP),
		}},
		completions: openaisdk.NewChatCompletionService(
			option.WithAPIKey(apiKey),
			option.WithBaseURL(baseURL),
			option.WithMaxRetries(0),
			option.WithHTTPClient(client),
		),
		name: name,
	}
}

// Stream implements ai.Model. A stream that ends without a finish reason, which OpenAI
// sends in its last chunk, ends with ai.ErrIncomplete.
func (m *Model) Stream(ctx context.Context, request ai.Request) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		params, err := m.params(request)
		if err != nil {
			yield("", err)
			return
		}

		// Cancel the request before closing the body when iteration stops: closing first
		// makes net/http drain the body for up to 50 ms to reuse the connection, while
		// cancelling closes the connection, so the provider stops generating at once.
		requestCtx, cancel := context.WithCancel(ctx)
		start := time.Now()

		providerRequestID := ""
		logger := telemetry.Logger(ctx).With("model", m.name, "provider", "openai")
		defer func() {
			logger.InfoContext(
				ctx,
				"Provider stream finished",
				"provider_request_id",
				providerRequestID,
				"latency_ms",
				time.Since(start).Milliseconds(),
			)
		}()

		stream := m.completions.NewStreaming(
			requestCtx,
			params,
			option.WithMiddleware(captureRequestID(&providerRequestID)),
		)

		defer func() {
			cancel()

			_ = stream.Close()
		}()

		finished := false

		for stream.Next() {
			for _, choice := range stream.Current().Choices {
				if choice.FinishReason != "" {
					finished = true
				}

				if choice.Delta.Content != "" && !yield(choice.Delta.Content, nil) {
					return
				}
			}
		}

		switch err := stream.Err(); {
		case ctx.Err() != nil:
			yield("", fmt.Errorf("OpenAI stream: %w", ctx.Err()))
		case err != nil:
			yield("", fmt.Errorf("OpenAI stream: %w", err))
		case !finished:
			yield("", ai.ErrIncomplete)
		}
	}
}

func (m *Model) params(request ai.Request) (openaisdk.ChatCompletionNewParams, error) {
	messages := make([]openaisdk.ChatCompletionMessageParamUnion, 0, len(request.Messages))

	for _, message := range request.Messages {
		switch message.Role {
		case ai.RoleSystem:
			messages = append(messages, openaisdk.SystemMessage(message.Content))
		case ai.RoleUser:
			if len(message.Images) == 0 {
				messages = append(messages, openaisdk.UserMessage(message.Content))
			} else {
				parts := []openaisdk.ChatCompletionContentPartUnionParam{}
				if message.Content != "" {
					parts = append(parts, openaisdk.TextContentPart(message.Content))
				}

				for _, url := range message.Images {
					parts = append(
						parts,
						openaisdk.ImageContentPart(
							openaisdk.ChatCompletionContentPartImageImageURLParam{URL: url, Detail: "high"},
						),
					)
				}

				messages = append(messages, openaisdk.UserMessage(parts))
			}
		case ai.RoleAssistant:
			messages = append(messages, openaisdk.AssistantMessage(message.Content))
		default:
			return openaisdk.ChatCompletionNewParams{}, fmt.Errorf("unknown message role %q", message.Role)
		}
	}

	params := openaisdk.ChatCompletionNewParams{Model: m.name, Messages: messages}
	if request.MaxTokens > 0 {
		params.MaxCompletionTokens = openaisdk.Int(int64(request.MaxTokens))
	}

	return params, nil
}

func captureRequestID(id *string) option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		response, err := next(req)
		if response != nil && response.StatusCode == http.StatusTooManyRequests {
			telemetry.Throttled()
		}

		if response != nil {
			*id = response.Header.Get("X-Request-ID")
		}

		return response, err
	}
}
