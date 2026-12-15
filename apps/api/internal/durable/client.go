// Package durable is Lambda's narrow Temporal adapter (ADR 0017). It is the only importer of
// go.temporal.io. Workflows here only sequence activities and react to signals and timers; every
// activity calls an owning domain service, which keeps authoritative state in PostgreSQL.
// Payloads carry identifiers, epochs, indexes, outcome classes and digests, never content.
package durable

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"

	"github.com/Glioh/lambda/apps/api/internal/config"
)

// Client is a connected Temporal client bound to one namespace and task-queue prefix.
type Client struct {
	c      client.Client
	cfg    config.Temporal
	logger *slog.Logger
}

// ErrDisabled reports that Temporal is not configured.
var ErrDisabled = errors.New("durable execution is not configured")

// Dial connects to the configured frontend and verifies it answers. The data converter refuses
// any payload over maxPayloadBytes, so content cannot reach workflow history by accident.
func Dial(ctx context.Context, cfg config.Temporal, logger *slog.Logger) (*Client, error) {
	if !cfg.Enabled() {
		return nil, ErrDisabled
	}

	options := client.Options{
		HostPort:      cfg.Address,
		Namespace:     cfg.Namespace,
		Logger:        tlog.NewStructuredLogger(logger.With("component", "temporal")),
		DataConverter: dataConverter(),
	}
	if cfg.APIKey != "" {
		options.ConnectionOptions.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
		options.Credentials = client.NewAPIKeyStaticCredentials(cfg.APIKey)
	}

	c, err := client.DialContext(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("dial temporal: %w", err)
	}

	return &Client{c: c, cfg: cfg, logger: logger}, nil
}

// Close releases the connection. Workers using the client must be stopped first.
func (c *Client) Close() { c.c.Close() }

func (c *Client) queue(name string) string { return c.cfg.TaskQueuePrefix + "-" + name }

func dataConverter() converter.DataConverter {
	return converter.NewCodecDataConverter(converter.GetDefaultDataConverter(), boundedCodec{})
}
