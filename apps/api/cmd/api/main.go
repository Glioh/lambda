package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/s3"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// objectDeletionEvery is how often recorded object deletions are retried (ADR 0004 amendment).
const objectDeletionEvery = time.Minute

func main() {
	telemetry.ConfigureMetrics(os.Getenv("LAMBDA_METRICS_ENV"), os.Stdout)

	var level slog.LevelVar

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &level}))
	slog.SetDefault(logger)

	if err := run(logger, &level); err != nil {
		logger.Error("API server failed", "error", err)
		os.Exit(1)
	}
}

//nolint:gocognit // Process wiring: optional owners and their background loops in dependency order.
func run(logger *slog.Logger, level *slog.LevelVar) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	level.Set(cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL, cfg.DatabasePools.API)
	if err != nil {
		return err
	}
	defer pool.Close()

	verifier, err := workos.NewRestrictedVerifier(ctx, cfg.WorkOSClientID, workos.BaseURL, logger, cfg.OwnerID)
	if err != nil {
		return err
	}

	directory := workos.NewDirectory(cfg.WorkOSAPIKey, workos.BaseURL)
	credits := usage.NewService(pool)

	var (
		attachments *attachment.Service
		objects     storage.Store
	)

	if cfg.R2.AccountID != "" {
		objects = s3.New(
			&http.Client{Timeout: 30 * time.Second},
			"https://"+cfg.R2.AccountID+".r2.cloudflarestorage.com",
			cfg.R2.Bucket,
			cfg.R2.AccessKey,
			cfg.R2.SecretKey,
		)
		attachments = attachment.NewService(pool, objects, logger)
	}

	projects := project.NewService(pool, attachments)
	chats := chat.NewService(pool, projects, credits, attachments)
	agentRuns := agent.NewService(pool, chats)
	durableBilling(agentRuns, credits, cfg.AgentDurableModel)
	agentRuns.SetControls(agent.Controls{
		Disabled: cfg.AgentDisabled, ToolsDisabled: cfg.AgentToolsDisabled,
		ConnectorsDisabled: cfg.AgentConnectorsDisabled, CodeDisabled: cfg.AgentCodeDisabled,
		SandboxDisabled: cfg.AgentSandboxDisabled, BlockedTools: cfg.AgentBlockedTools,
	})

	// The sandbox boundary is service-level only: it is wired so a terminal run releases its
	// sandbox, but no tool, route or model-facing path can create one yet.
	var sandboxes *sandbox.Service

	if cfg.E2B.Enabled() {
		provider, err := e2b.New(e2b.Options{APIKey: cfg.E2B.APIKey, APIBaseURL: cfg.E2B.APIBaseURL})
		if err != nil {
			return err
		}

		sandboxes, err = sandbox.NewService(pool, provider, sandbox.Config{
			TemplateID: cfg.E2B.TemplateID, ConfigVersion: "e2b-restricted-v1", Env: cfg.E2B.Env,
		}, logger)
		if err != nil {
			return err
		}

		agentRuns.SetRunReleaser(sandboxes)
		sandboxes.SetAdmissionDisabled(cfg.AgentSandboxDisabled)
	}

	// With Temporal configured, maintenance runs as scheduled jobs on cmd/worker (ADR 0017): each
	// job has exactly one scheduler, so the in-process loops below stay off.
	var (
		workflows   *durable.Client
		durableRuns httpapi.DurableRuns
	)

	if cfg.Temporal.Enabled() {
		workflows, err = durable.Dial(ctx, cfg.Temporal, logger)
		if err != nil {
			return err
		}
		defer workflows.Close()

		if cfg.AgentDurableEnabled {
			durableRuns = workflows
		}
	}

	inProcessMaintenance := workflows == nil

	secretStore, err := newSecretStore(cfg.Secrets, pool, logger)
	if err != nil {
		return err
	}

	model := openai.NewModel(http.DefaultClient, cfg.OpenAIKey, cfg.OpenAIBaseURL, cfg.ChatModel)
	server := httpapi.NewServer(httpapi.Dependencies{
		Durable:               durableRuns,
		Attachments:           attachments,
		Authenticator:         verifier,
		Users:                 user.NewService(pool, directory, logger),
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             agentRuns,
		AgentEngineeringUsers: cfg.AgentEngineeringUsers,
		Completions: chat.NewCompletion(
			chats,
			model,
			openai.NewModel(http.DefaultClient, cfg.OpenAIKey, cfg.OpenAIBaseURL, cfg.TitleModel),
			cfg.ChatTimeout,
			cfg.VisionTimeout,
		),
		Logger:  logger,
		Secrets: secretStore,
	})

	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}

	if attachments != nil && inProcessMaintenance {
		sweepCtx, stopSweep := context.WithCancel(ctx)

		sweepDone := make(chan struct{})
		go func() { defer close(sweepDone); attachments.RunSweep(sweepCtx) }()

		defer func() { stopSweep(); <-sweepDone }()

		// Retries recorded object deletions of both Attachments and Artifacts.
		deletions := storage.NewDeletions(pool, objects, storage.DeletionRetry{}, logger)
		drainCtx, stopDrain := context.WithCancel(ctx)

		drainDone := make(chan struct{})
		go func() { defer close(drainDone); deletions.Run(drainCtx, objectDeletionEvery) }()

		defer func() { stopDrain(); <-drainDone }()
	}

	if sandboxes != nil {
		// The sweeper retries failed teardowns and finds orphans; it is cancelled and joined before
		// sandboxes are shut down, and both finish before the pool closes.
		sandboxCtx, stopSandboxes := context.WithCancel(ctx)

		sandboxDone := make(chan struct{})
		go func() {
			defer close(sandboxDone)

			if inProcessMaintenance {
				sandboxes.RunSweeper(sandboxCtx)
			}
		}()

		defer func() {
			stopSandboxes()
			<-sandboxDone

			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxShutdownTimeout)
			defer cancel()

			if err := sandboxes.Shutdown(shutdownCtx); err != nil {
				logger.Error("sandbox shutdown left cleanup pending", "error_class", sandbox.ErrorClass(err))
			}
		}()
	}

	if sandboxes != nil && objects != nil {
		artifacts, err := artifact.NewService(pool, sandboxes, attachments, objects, artifact.Limits{}, logger)
		if err != nil {
			return err
		}

		agentRuns.SetContextArtifacts(artifacts)

		if inProcessMaintenance {
			sweepCtx, stopSweep := context.WithCancel(ctx)

			sweepDone := make(chan struct{})
			go func() { defer close(sweepDone); artifacts.RunSweep(sweepCtx) }()

			defer func() { stopSweep(); <-sweepDone }()
		}
	}

	handler, _ := server.Routes()

	if inProcessMaintenance {
		billingCtx, stopBilling := context.WithCancel(ctx)

		billingDone := make(chan struct{})
		go func() { defer close(billingDone); credits.RunAgentReconciliation(billingCtx, logger) }()

		defer func() { stopBilling(); <-billingDone }()
	}

	return httpapi.Serve(ctx, listener, handler, logger)
}

// newSecretStore enables the secrets manager only with a KEK ring; without one its routes answer 503.
func newSecretStore(cfg config.Secrets, pool *pgxpool.Pool, logger *slog.Logger) (*secrets.Service, error) {
	if !cfg.Enabled() {
		return nil, nil
	}

	ring, err := secrets.NewKeyring(cfg.ActiveKEK, cfg.KEKs)
	if err != nil {
		return nil, err
	}

	return secrets.NewService(pool, ring, logger), nil
}

// sandboxShutdownTimeout bounds the final destroy of in-flight sandboxes after the server drains.
const sandboxShutdownTimeout = 20 * time.Second

// durableBilling quotes durable runs against the configured live model's rate card (ADR 0017
// amendment 2026-12-12). Detach (this process) freezes the quote; the worker reserves and settles.
func durableBilling(runs *agent.Service, credits *usage.Service, m config.DurableModel) {
	if m.Enabled() {
		runs.SetDurableBilling(credits, agent.DurableBillingPlan{
			RateVersion: m.RateVersion,
			Rates: usage.AgentRateCard{
				ModelSnapshot: m.Model, InputPerMillion: m.InputPerMillion, CachedPerMillion: m.CachedPerMillion,
				OutputPerMillion: m.OutputPerMillion, SandboxPerSecond: m.SandboxPerSecond,
			},
		})
	}
}
