// Command worker hosts Lambda's Temporal workers (ADR 0017): durable agent runs on the agent
// queue and scheduled maintenance (object deletion retries, attachment, artifact and sandbox
// sweeps, agent billing and durable-run reconciliation) on the maintenance queue.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/s3"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

func main() {
	telemetry.ConfigureMetrics(os.Getenv("LAMBDA_METRICS_ENV"), os.Stdout)

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(logger); err != nil {
		logger.Error("worker failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	if !cfg.Temporal.Enabled() {
		return errors.New("TEMPORAL_ADDRESS is required for the worker")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL, cfg.DatabasePools.Worker)
	if err != nil {
		return err
	}
	defer pool.Close()

	credits := usage.NewService(pool)

	var (
		attachments *attachment.Service
		objects     storage.Store
	)

	if cfg.R2.AccountID != "" {
		objects = s3.New(&http.Client{Timeout: 30 * time.Second},
			"https://"+cfg.R2.AccountID+".r2.cloudflarestorage.com",
			cfg.R2.Bucket, cfg.R2.AccessKey, cfg.R2.SecretKey)
		attachments = attachment.NewService(pool, objects, logger)
	}

	chats := chat.NewService(pool, project.NewService(pool, attachments), credits, attachments)
	runs := agent.NewService(pool, chats)
	durableBilling(runs, credits, cfg.AgentDurableModel)
	runs.SetControls(agent.Controls{
		Disabled: cfg.AgentDisabled, ToolsDisabled: cfg.AgentToolsDisabled,
		ConnectorsDisabled: cfg.AgentConnectorsDisabled, CodeDisabled: cfg.AgentCodeDisabled,
		SandboxDisabled: cfg.AgentSandboxDisabled, BlockedTools: cfg.AgentBlockedTools,
	})

	workflows, err := durable.Dial(ctx, cfg.Temporal, logger)
	if err != nil {
		return err
	}
	defer workflows.Close()

	jobs := []durable.Job{
		{Name: "agent_billing_reconcile", Every: time.Minute, Timeout: time.Minute, Run: credits.ReconcileExpiredAgent},
		workflows.ReconcileAgentRunsJob(runs, 2*time.Minute),
	}

	if attachments != nil {
		deletions := storage.NewDeletions(pool, objects, storage.DeletionRetry{}, logger)
		jobs = append(jobs,
			// Retries recorded object deletions of both Attachments and Artifacts (ADR 0004 amendment).
			durable.Job{Name: "object_deletions", Every: time.Minute, Timeout: 2 * time.Minute, Run: deletions.Drain},
			durable.Job{Name: "attachment_sweep", Every: time.Hour, Timeout: 5 * time.Minute, Run: attachments.Sweep},
			durable.Job{
				Name: "attachment_orphan_sweep", Every: attachment.OrphanSweepEvery, Timeout: 5 * time.Minute,
				Run: attachments.SweepOrphans,
			},
		)
	}

	//nolint:nestif // Sandbox and artifact owners are optional and depend on each other.
	if cfg.E2B.Enabled() {
		provider, err := e2b.New(e2b.Options{APIKey: cfg.E2B.APIKey, APIBaseURL: cfg.E2B.APIBaseURL})
		if err != nil {
			return err
		}

		sandboxes, err := sandbox.NewService(pool, provider, sandbox.Config{
			TemplateID: cfg.E2B.TemplateID, ConfigVersion: "e2b-restricted-v1", Env: cfg.E2B.Env,
		}, logger)
		if err != nil {
			return err
		}

		runs.SetRunReleaser(sandboxes)
		sandboxes.SetAdmissionDisabled(cfg.AgentSandboxDisabled)

		enableDurableCode(runs, sandboxes, cfg)

		jobs = append(jobs, durable.Job{
			Name: "sandbox_sweep", Every: 30 * time.Second, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error { _, err := sandboxes.SweepOnce(ctx); return err },
		})

		if objects != nil {
			artifacts, err := artifact.NewService(pool, sandboxes, attachments, objects, artifact.Limits{}, logger)
			if err != nil {
				return err
			}

			jobs = append(jobs,
				durable.Job{Name: "artifact_sweep", Every: time.Hour, Timeout: 5 * time.Minute, Run: artifacts.Sweep},
				durable.Job{
					Name: "artifact_orphan_sweep", Every: artifact.OrphanSweepEvery, Timeout: 5 * time.Minute,
					Run: artifacts.SweepOrphans,
				},
			)
		}
	}

	if err := workflows.EnsureSchedules(ctx, jobs); err != nil {
		return err
	}

	var activities *durable.AgentActivities
	if cfg.AgentDurableEnabled {
		// Scripted scenarios use the deterministic mock model; any other request uses the
		// configured live model, which is always billed. Without one such requests fail closed.
		activities = &durable.AgentActivities{Runs: runs, ModelFor: agent.DurableModelFor(liveModel(cfg))}
	}

	logger.Info("durable worker started", "agent_runs", activities != nil, "jobs", len(jobs))

	return workflows.RunWorkers(ctx, durable.WorkerOptions{}, jobs, activities)
}

// enableDurableCode wires durable Code Mode only when its existing flags allow it (both default
// to disabled); the controls keep the tool out of every catalog otherwise.
func enableDurableCode(runs *agent.Service, sandboxes *sandbox.Service, cfg config.Config) {
	if !cfg.AgentCodeDisabled && !cfg.AgentSandboxDisabled {
		runs.SetCodeSandbox(sandboxes)
	}
}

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

func liveModel(cfg config.Config) ai.InvocationModel {
	if !cfg.AgentDurableModel.Enabled() {
		return nil
	}

	return openai.NewModel(
		&http.Client{Timeout: 2 * time.Minute},
		cfg.OpenAIKey,
		cfg.OpenAIBaseURL,
		cfg.AgentDurableModel.Model,
	)
}
