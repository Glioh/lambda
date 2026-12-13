# ADR 0004: Rewrite the Lambda Backend in Go

- Status: Accepted
- Date: 2026-12-05

## Decision

Lambda's backend is rewritten in Go and replaces the Fastify/TypeScript API in a
single big-bang cutover. GitHub issue work pauses until the cutover; afterwards all
backend work happens in Go. Lambda has not been deployed, so the cutover has no data
backfill, user migration, or downtime concerns.

The Go backend is built on the target domain model from day one (Project Workspace →
Chat → Message, chat-scoped routes, Lambda-owned User identity) rather than porting
the current `Project → Message` shape and migrating it later. Branches stay out of
scope; edit and retry keep their current delete-later-Messages behavior.

Choices:

- During the build, Fastify moves to `apps/api-legacy` and Go is built in `apps/api`.
- The API is REST-style HTTP with SSE for streaming. Contracts are code-first with
  `huma`: Go types generate `openapi.json`, which is validated by Redocly and consumed by
  Kubb to generate the committed web client; CI fails on generation drift. Fastify and
  TypeBox are removed.
- Chat SSE streaming moves from Next.js into Go, and the web client cuts over in the same
  release.
- Persistence uses `pgx` + `sqlc` with `goose` migrations. Prisma is removed from the
  whole repository, including the web app.
- LLM access goes through a small Lambda-owned streaming interface with one OpenAI
  adapter (`openai-go`, configurable base URL). The Vercel AI SDK plans are dropped.
- No Rust for now. A Rust Worker is justified only when a profile shows a CPU-bound Go
  hotspot or a feature is inherently CPU-heavy (e.g. document ingestion, exact
  tokenization), and it consumes queued jobs rather than serving requests inline.
- The current TypeScript backend is benchmarked first so the Go backend can be compared
  against a baseline.

## Why

The open architecture issues (#68–#77) were about to reshape the backend in TypeScript;
doing them in Go directly avoids building the target architecture twice. Go fits
Lambda's streaming, cancellation, and future long-running agent work, and ships as a
single binary. The backend is not CPU-bound today, so this is a strategic and
operational choice, not a raw-performance one — which is also why Rust is deferred.

## Consequences

- No explicit scale target was set; success is judged against the TypeScript baseline.
- Issues #68, #72, #73, #77 are superseded; #69–#71, #74, #76 fold into the Go work.
- The web app must send a Bearer token to the API instead of forwarding cookies.
- There is no job queue yet; generation runs in the request goroutine. Attachment
  objects are cleaned up by a best-effort delete after the database delete plus a
  periodic orphan sweep. **This is a temporary system:** when a job queue is introduced,
  replace the sweep with queued, retryable cleanup jobs. _(Superseded, see the
  amendment below.)_
- Go tests follow Go conventions (`*_test.go` beside the code), not the TypeScript
  `src/` + `test/` split.

## Amendment (2026-12-12): queued object cleanup

Temporal became the job queue (ADR 0017), so the temporary cleanup above is replaced:

- Every Attachment or Artifact row that deletes or releases its object key records the key in
  `object_deletions` in the same transaction. PostgreSQL triggers (migration 00023) write the
  record, so foreign-key cascades (User, Project Workspace, Chat, Message and agent-run
  deletion) are covered without each initiating owner collecting keys. An object that never had
  a row (a finalized copy whose row update lost a race) is recorded explicitly.
- After commit the owner attempts the delete at once and removes the record on success. The
  `object_deletions` maintenance job (a Temporal Schedule every minute; an in-process loop when
  Temporal is not configured, never both) retries the rest with exponential backoff (30 s
  doubling, capped at 6 h) and parks a record after 20 failed attempts for an operator instead
  of dropping it. Deleting a missing object is success, so every attempt is idempotent; the
  payload is only the job name.
- The bucket-listing orphan sweeps remain only as a daily backstop for objects that never got a
  record, such as a PUT through a still-valid five-minute upload URL after its Attachment was
  deleted, or an upload that finished after its pending Artifact row expired. Row expiry
  (unattached Attachments after 24 hours, stale pending Artifacts after an hour) stays hourly.
