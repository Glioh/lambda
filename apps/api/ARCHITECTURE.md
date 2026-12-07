# Lambda Go Backend Architecture

**Status:** Adopted target design for the Go migration; implementation must be verified against the current repository.  
**Audience:** Lambda developers, lead architects, and all coding agents.  
**Intended repository location:** `apps/api/ARCHITECTURE.md` (or the existing canonical architecture-document location if one already exists).  
**Scope:** Go backend organization, ownership, dependencies, persistence, HTTP contracts, concurrency, testing, and architectural enforcement.

## 1. Mandate for all developers and agents

Lambda is moving from a Next.js frontend and TypeScript/Fastify backend to a Next.js frontend and Go backend. Adopt a **domain-oriented modular monolith with centralized HTTP transport and SQL sources, compiler-enforced persistence import boundaries, and explicit dependency composition**.

This document is the target architecture and the placement policy for new backend functionality. It supersedes the earlier Fastify folder conventions and the initial Go proposal with a single shared generated sqlc package. Preserve established product behavior and useful architectural principles, not obsolete implementation details.

Our priorities are:

- Developer readability, discoverability, and low-friction feature development.
- Deterministic placement: two independent developers or agents should identify approximately the same owning package and files for a feature.
- Idiomatic Go: cohesive packages, package-level visibility, implicit interfaces, explicit construction, and colocated tests.
- Correctness, security, concurrency safety, and scalable operation.
- Minimal boilerplate, unnecessary wrappers, and architectural ceremony.
- Mechanically enforced boundaries wherever practical.

**Be strict about ownership and dependency direction, and flexible about implementation details within those boundaries.** A folder tree is not a reason to create empty packages, interfaces, or files. Implement real functionality now when it is within scope and feasible; do not defer necessary work merely because it could become another user story. If a decision conflicts with correctness, verified Go conventions, or developer experience, raise the conflict with evidence and propose a simpler alternative rather than silently deviating.

Before editing, inspect the current working tree, relevant tests, dependency versions, migration status, and existing architecture decisions. Current executable behavior and verified accepted decisions take precedence over stale documentation. Research official documentation and relevant production repositories before making substantive architectural choices. Do not blindly copy another project or treat an old handoff as proof that a feature is implemented.

### Lambda decisions and repository mapping

Recorded 2026-12-07; these resolve the points this document leaves to the repository.

- **Naming.** `project` is the code name for the Project Workspace domain (`CONTEXT.md`).
  Prose and `chat` use "Chat", never "conversation".
- **Titles.** `chat` generates a Project Workspace's title from its first Chat (GO-08) and saves
  it through `project.SetGeneratedName`. `project` owns the name and `name_source`: Users may
  rename at any time, and an automatic title only replaces the default name (ADR 0007).
- **Starting a Chat.** `chat` owns `Start`, which creates a Project Workspace (through
  `project.CreateTx`), its first Chat and first Message in one transaction, because `chat`
  already depends on `project`. `chat` likewise marks Project Workspace activity through
  `project.TouchTx`.
- **Credits.** Every operation that will produce an AI response (start, send, edit-and-resend,
  retry) spends one Credit with `usage.ChargeTx` inside its own transaction, so the Credit is
  spent exactly when the history change commits. Title generation is free. There are no
  refunds, as in the TypeScript API. Each of these accepts an `Idempotency-Key` recorded in
  the same transaction (ADR 0008) and starts a new generation (below).
- **Chat history, locking and generations.** See "Chat history concurrency" below.
- **HTTP and OpenAPI.** huma v2, code-first (ADR 0004). Handlers are huma operation methods on
  `httpapi.Server` (`func (s *Server) op(ctx, *Input) (*Output, error)`) registered in
  `routes.go`; the plain `(w, r)` examples below illustrate placement only. Huma types
  generate `apps/api/openapi.json` → Redocly → Kubb.
- **Locations.** `apps/api/openapi.json` stays at the module root (Redocly and Kubb read it),
  not in `openapi/`. Besides `cmd/api` there are `cmd/openapi` (contract export) and
  `cmd/migrate` (goose up). `migrations/migrations.go` embeds the migration files.
  `internal/database/databasetest` gives tests a fresh migrated database. Black-box HTTP
  tests live in `test/`.

### Chat history concurrency

**Order.** Messages are ordered by `messages.position`, unique per Chat and assigned as the
next position while the Chat's row is locked. Edit and retry truncate with `position > n`.
Message IDs are random and timestamps can tie, so neither orders a Chat.

**Lock order.** Every transaction that changes Chat history takes locks in this order, and
any new operation touching these rows must keep it. `chat.changeHistory` owns steps 1 to 3
and 6: an operation passes it a plan that validates under the Chat lock with read-only
access and returns one change. `chat.commitChange` then spends exactly one Credit, applies
the change and starts the generation (steps 4 and 5); `Start` calls it on its uncommitted
Chat. A test in `internal/chat` fails if anything else charges, writes Messages, holds or
touches the Workspace.

| #   | Lock                                           | Taken by                            | Waits only for                                       |
| --- | ---------------------------------------------- | ----------------------------------- | ---------------------------------------------------- |
| 1   | `chat_requests` row (new insert only)          | keyed requests (`ClaimChatRequest`) | the same key's first request, at most 3 s (ADR 0008) |
| 2   | `project_workspaces` row, `FOR KEY SHARE`      | `project.HoldTx`                    | a Project Workspace delete                           |
| 3   | `chats` row, `FOR UPDATE`                      | `LockOwnedChat`                     | other history changes to this Chat, a delete         |
| 4   | `credit_usage` row                             | `usage.ChargeTx`, in `commitChange` | the User's other Credit-spending changes             |
| 5   | `messages` rows, `chats.pending_generation_id` | the change, in `commitChange`       | nothing new: the Chat lock covers them               |
| 6   | `project_workspaces` row, `FOR NO KEY UPDATE`  | `project.TouchTx`, last             | other changes in this Workspace, a rename            |

Foreign-key checks take `FOR KEY SHARE` on the referenced row: inserting a Message on the
Chat (already locked at step 3), the first Credit charge and a new key record on the
`users` row. A Project Workspace delete locks the Workspace, then cascades to its Chats,
their Messages, Attachments and `chat_requests`; it conflicts with step 2, so it waits for
running history changes, and changes that start after it find nothing (404). A rename takes
only the Workspace row. Holding the Workspace with `KEY SHARE` rather than updating it first
keeps independent Chats of one Workspace from waiting for each other until step 6; measured
with 8 Chats in one Workspace, it raised throughput from about 650 to 750 sends a second.
All of a User's changes still take turns at step 4, so that limit is per User, not per Chat.

Step 1 is safe before step 2 only because the claim inserts a new row: its `chat_id` is NULL
and uncommitted, so a delete's cascade cannot find it. A transaction that changes Chat
history must never hold a lock on a _committed_ `chat_requests` row while it takes a later
lock: that row names a Chat, the delete reaches it last through its cascade, and the two wait
for each other. Reusing an expired key once did this (it took over the old record in place);
expired records are now deleted before the transaction, and a claim that meets any committed
record only locks it to replay it, which takes no further lock. The pre-transaction cleanup
uses `SKIP LOCKED` throughout, so it never waits. `docs/research/go-backend-correctness-audit.md`
has the full lock graph and the reproduction.

Deleting a User is not offered yet, and a plain `DELETE FROM users` deadlocks with a running
first charge: it holds the `users` row and cascades to the Chat (step 3), while the charge's
foreign-key check waits for the `users` row. Account deletion must first delete the User's
Project Workspaces, which follows the order above, then the User.

**Generations.** Every Credit-spending change (start, send, edit-and-resend, retry) sets
`chats.pending_generation_id` to a new UUID at step 5. It names the answer the Chat is
waiting for; one Credit pays for one generation. No transaction stays open across AI
inference or streaming, so GO-08 must:

1. Read `pending_generation_id` and the history in one short transaction holding the Chat
   lock, and refuse to answer when it is NULL (nothing is owed, so no free answers).
2. Run inference with no transaction open.
3. Store the answer in a second short transaction holding the Chat lock, with
   `UPDATE chats SET pending_generation_id = NULL WHERE id = $1 AND pending_generation_id = $2`,
   inserting the answer only if that updated a row.

A newer change supersedes every older attempt, even a retry of the unchanged prompt, which
the prompt's `id`, `updated_at` and position cannot detect. Clearing in the same statement
stores at most one answer per generation, and deleting the Chat discards any attempt.

**Sidebar pages.** `GET /api/projects` pages by `(updated_at, id)`, newest first.
`updated_at` only moves forward: activity and renames set it to
`greatest(updated_at, clock_timestamp())`. Not `now()`, which is when the transaction began:
a history change that waited for a lock would write a time older than a change that
committed while it waited, and a Workspace already listed could fall behind the cursor and
be listed again. So a Project Workspace active during paging jumps ahead of the cursor: it
can be missed by later pages but never listed twice, and untouched ones are each listed once. Clients refetch from the
first page after any change they make or observe, and key merged pages by `id` (GO-10).

## 2. System architecture

```text
Browser / Next.js SSR
         │ REST / HTTP + SSE
         ▼
      httpapi                     transport, not business policy
         │
         ▼
   application domains           chat, project, attachment, usage, user
         │                        deliberate, acyclic domain interactions
         ├───────────────┬─────────────────┐
         ▼               ▼                 ▼
 private sqlc queries    ai                storage
         │               │                 │
   shared pgx pool       provider adapters object-storage adapter
         │               │                 │
     PostgreSQL          AI providers      S3 or configured storage
```

`cmd/api` is the composition root: it constructs infrastructure, providers, services and the HTTP server, wires their dependencies, and owns startup and shutdown. Authentication resolves the caller's identity at the API boundary; domain services authorize operations on specific resources.

Keep one Go application/module, one PostgreSQL schema and migration history, and one shared PostgreSQL pool per API process unless a demonstrated operational requirement changes that decision. Next.js and Go are independently deployable. Prefer a single public origin via deployment routing where practical, with SSR calling the API through an appropriate internal URL. Do not force every request through a Next.js runtime proxy if deployment routing is sufficient. Protect any frontend-owned authentication routes from overly broad API routing rules.

Do not create internal network services just to reproduce package boundaries. Specialized Rust computation or inference infrastructure is separate research and must be justified by reproducible measurements; it is not required to adopt this architecture.

## 3. Canonical folder structure

The following is the target naming and ownership layout as Lambda grows, not an inventory of existing files or a mandate to scaffold unimplemented features. Only create files and packages with real responsibilities. Existing compatible tooling locations may be preserved with a documented mapping.

```text
lambda/
├── apps/
│   ├── web/                           # Next.js, React, SSR, TanStack Query
│   └── api/
│       ├── cmd/
│       │   └── api/
│       │       └── main.go            # Composition root; runtime lifecycle
│       ├── internal/
│       │   ├── httpapi/               # HTTP transport only
│       │   │   ├── server.go
│       │   │   ├── routes.go
│       │   │   ├── chat.go
│       │   │   ├── chat_message.go    # If message handlers warrant subdivision
│       │   │   ├── chat_completion.go # SSE completion transport
│       │   │   ├── project.go
│       │   │   ├── attachment.go
│       │   │   ├── usage.go
│       │   │   ├── user.go
│       │   │   ├── response.go
│       │   │   ├── errors.go
│       │   │   └── middleware/        # Reusable HTTP middleware
│       │   ├── chat/                  # Chat lifecycle
│       │   │   ├── service.go
│       │   │   ├── chat.go
│       │   │   ├── message.go
│       │   │   ├── completion.go
│       │   │   ├── context.go
│       │   │   ├── title.go
│       │   │   ├── errors.go
│       │   │   ├── message_test.go
│       │   │   ├── completion_test.go
│       │   │   └── internal/
│       │   │       └── chatdb/        # Generated; importable only by chat subtree
│       │   │           ├── db.go
│       │   │           ├── models.go
│       │   │           ├── chat.sql.go
│       │   │           └── message.sql.go
│       │   ├── project/
│       │   │   ├── service.go
│       │   │   ├── project.go
│       │   │   ├── project_test.go
│       │   │   └── internal/projectdb/
│       │   ├── attachment/
│       │   │   ├── service.go
│       │   │   ├── attachment.go
│       │   │   ├── upload.go
│       │   │   ├── validation.go
│       │   │   ├── upload_test.go
│       │   │   └── internal/attachmentdb/
│       │   ├── usage/
│       │   │   ├── service.go
│       │   │   ├── credits.go
│       │   │   ├── accounting.go
│       │   │   ├── credits_test.go
│       │   │   └── internal/usagedb/
│       │   ├── user/
│       │   │   ├── service.go
│       │   │   ├── user.go
│       │   │   └── internal/userdb/
│       │   ├── auth/
│       │   │   ├── auth.go
│       │   │   ├── principal.go
│       │   │   └── workos/            # Concrete identity provider
│       │   ├── ai/
│       │   │   ├── service.go
│       │   │   ├── provider.go
│       │   │   ├── stream.go
│       │   │   ├── model.go
│       │   │   ├── usage.go
│       │   │   ├── openai/
│       │   │   └── anthropic/
│       │   ├── database/
│       │   │   ├── database.go        # Shared pool / transaction primitives
│       │   │   └── queries/           # Handwritten SQL source of truth
│       │   │       ├── chat/
│       │   │       │   ├── chat.sql
│       │   │       │   └── message.sql
│       │   │       ├── project/project.sql
│       │   │       ├── attachment/attachment.sql
│       │   │       ├── usage/usage.sql
│       │   │       └── user/user.sql
│       │   ├── storage/
│       │   │   ├── storage.go
│       │   │   └── s3/
│       │   ├── constants/             # Genuinely shared product constants
│       │   │   └── attachment.go
│       │   └── config/                # Runtime configuration
│       ├── migrations/                # Goose; one schema history
│       ├── openapi/                   # Public API contract/artifact
│       ├── sqlc.yaml                  # One generation entry per persistent domain
│       ├── .golangci.yml
│       ├── ARCHITECTURE.md
│       ├── AGENTS.md
│       ├── go.mod
│       └── go.sum
└── packages/
    └── api-client/                    # OpenAPI-derived TypeScript client
```

### Placement algorithm

1. Is this HTTP request/response behavior? Use `httpapi/<domain>.go` or its established capability-specific file.
2. Is this a product decision, invariant, authorization check, or use case? Use the owning domain package.
3. Is this a SQL statement? Use `database/queries/<owning-domain>/<resource>.sql`.
4. Is this database schema evolution? Use `migrations/`.
5. Is this generated persistence code? Regenerate the owning domain's private `<domain>db` package; never edit it manually.
6. Is this external inference, object storage, identity verification, or configuration? Use `ai/`, `storage/`, `auth/`, or `config/` respectively.
7. Is this a test? Place it beside the behavior under test by default.
8. If no existing owner fits, justify a new cohesive package and update this document before establishing a competing convention.

## 4. Domain and capability ownership

| Package      | Owns                                                                                                                                           | Does not own                                                   |
| ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `httpapi`    | Routes, request decoding, HTTP validation, status/errors, response serialization, SSE protocol, transport middleware                           | Product decisions, SQL, provider execution                     |
| `chat`       | Chat and message lifecycle, edit/retry/branch, completion policy, Chat context, title generation, Chat authorization and orchestration         | Byte storage, independent file lifecycle, provider protocol    |
| `project`    | Project Workspace lifecycle, name and title finalization, settings, project authorization and project rules                                    | Internal Chat operations                                       |
| `attachment` | Upload/finalization, file metadata, file validation, ownership, retrieval authorization, retention, cleanup, attachment association invariants | Chat history policy, physical storage protocol                 |
| `usage`      | Credits, quotas, reservations, settlement, refunds, idempotent accounting                                                                      | HTTP abuse prevention, provider wire-format decoding           |
| `user`       | Canonical Lambda user identity and account lifecycle                                                                                           | External session verification                                  |
| `auth`       | External identity verification, session/token mechanics, authenticated principal                                                               | Resource-specific authorization and account business policy    |
| `ai`         | Provider invocation, routing, streaming normalization, model capabilities, provider usage metadata                                             | Chat history mutation, credit accounting policy                |
| `database`   | Pool initialization, transaction primitives if needed, SQL source organization                                                                 | Product decisions                                              |
| `storage`    | Object storage and byte-level operations                                                                                                       | Attachment product policy, ownership, file limits              |
| `constants`  | Truly shared stable product/application values                                                                                                 | Every constant or an unrelated collection of utility functions |
| `config`     | Environment loading, runtime configuration and validation                                                                                      | Product logic, ad hoc environment reads from services          |

### Why attachments are separate, but messages and completions stay in chat

A database table, foreign key, route prefix or individual feature is not a package boundary. Attachments have an independent lifecycle: upload, metadata, validation, storage, access, cleanup and deletion. These remain meaningful even if all attachments currently participate in Chats. Chat owns when and how attachments enter Chat history; attachment owns validation and attachment-side persistence; storage owns the bytes.

Messages, edits, retries, title generation and completions share the Chat lifecycle and its consistency rules. Keep them in `chat/` as related files rather than building a separate service for each table or endpoint. Split only if an independently meaningful capability emerges.

A new package must represent a cohesive responsibility with a useful boundary. Consider independent lifecycle, invariants, dependency requirements, change patterns, public API and coordination costs. Default to extending an existing owner; do not use arbitrary file lengths or a mechanical scoring checklist. If a split introduces circular dependencies or cumbersome cross-package coordination, reconsider ownership.

### File naming within domains

| File              | Responsibility                                                                   |
| ----------------- | -------------------------------------------------------------------------------- |
| `service.go`      | Main service struct, constructor and dependency wiring local to the domain       |
| `<domain>.go`     | Primary domain types and core operations                                         |
| `<capability>.go` | Cohesive capability operations (e.g. `message.go`, `completion.go`, `upload.go`) |
| `validation.go`   | Substantial shared domain validation                                             |
| `store.go`        | Optional meaningful handwritten persistence mechanics                            |
| `errors.go`       | Domain errors when their size or reuse warrants a file                           |
| `<file>_test.go`  | Tests for the corresponding behavior                                             |

Keep small private helpers near their callers. Avoid vague `helpers`, `utils`, `common`, `types`, `models`, `interfaces`, `manager`, and `processor` dumping grounds. A precise capability name wins. Do not split a file just because it exceeds a numeric line-count threshold.

## 5. HTTP transport conventions

All ordinary HTTP handlers live in `package httpapi`. `routes.go` is the authoritative route composition point, optionally invoking resource-specific registration functions when it grows. `server.go` owns server construction and dependencies. Domain handlers use `<domain>.go`; subdivisions use `<domain>_<capability>.go`.

`chat.go` handles ordinary chat lifecycle endpoints, such as create/get/rename/delete. `chat_message.go` is a subdivision for message handlers when substantial. **`chat_completion.go` should be separate from ordinary chat CRUD** because completion endpoints require different HTTP mechanics: SSE headers, event framing, incremental writes and flushing, disconnects, cancellation, deadlines, and errors after headers are committed.

These are files in the same Go package, not independent controllers, services or packages. Both can declare methods on the same `Server` struct and access its unexported members without importing each other.

```go
// server.go (illustrative; imports omitted)
package httpapi

type Server struct {
    chat *chat.Service
}

// chat.go
func (s *Server) getChat(w http.ResponseWriter, r *http.Request) {
    // Decode request, call chat service, map result to JSON.
}

// chat_completion.go
func (s *Server) completeChat(w http.ResponseWriter, r *http.Request) {
    // Call chat completion operation, write and flush SSE events.
}
```

Transport validation checks request shape and protocol constraints. Domain validation enforces product rules even for non-HTTP callers. Never call SQL, implement product accounting, or invoke provider SDKs directly in handlers. Avoid separate SSE packages or abstract controllers unless real shared complexity warrants extraction.

SSE responsibilities are deliberately split:

- `httpapi/chat_completion.go`: HTTP/SSE protocol, flushing, client write errors and disconnect propagation.
- `chat/completion.go`: completion lifecycle, persistence, usage coordination, application cancellation and failure policy.
- `ai/`: provider stream decoding, normalization and provider-specific errors.

For streaming, validate as much as necessary before committing headers. Map post-header failures to the established stream error protocol rather than attempting another JSON HTTP response. Verify proxy buffering and idle timeouts, streaming write deadlines, cancellation and graceful shutdown. Do not silently change existing client event semantics during migration.

## 6. Go package semantics and dependency injection

A Go package is the encapsulation boundary; files in the same directory/package share package-level declarations. A file is an organizational subdivision, not a module that needs its own imports from sibling files. For example, `chat/message.go` and `chat/completion.go` can declare methods on `chat.Service` defined in `chat/service.go` and access private helpers declared elsewhere in that package.

Start with a cohesive service and explicit dependencies. Do not require exactly one struct per package. If completion, context building or other operations develop distinct dependency sets, use smaller private structs or functions within `package chat` rather than growing a god object or creating speculative new packages.

Prefer `chat.Service` over `chat.ChatService`. Use unexported declarations by default. Keep the public API small; do not expose generated persistence query objects, provider internals, or raw connection pools as exported service fields or getters. Package-level visibility is not permission to use package-level mutable globals.

Use concrete types when they are sufficient. Define small interfaces in the package that consumes them where an actual abstraction or testing seam is useful. Go's implicit implementation avoids separate interface, implementation, mock and adapter boilerplate. No mandatory interface per service, IoC container, service locator, reflection-based wiring, or generic factory.

### Composition root and provider dependencies

Construct concrete external implementations at startup and supply them to the consuming services. `cmd/api/main.go` is the initial composition root. If assembly grows, split startup code into well-named files in the same command package rather than adding a framework.

```go
provider := openai.New(cfg.OpenAIKey)
aiService := ai.NewService(provider)
```

`openai.New` here represents Lambda's concrete adapter in `ai/openai/`, not a requirement to use a particular external SDK constructor. It builds the provider implementation. `ai.NewService` accepts the capability the AI service needs, not a concrete OpenAI dependency.

Illustrative minimal interface (real contracts should be typed, streaming-aware, and reflect actual requirements):

```go
// ai/provider.go
package ai

import "context"

type Provider interface {
    Generate(ctx context.Context, prompt string) (string, error)
}
```

The adapter satisfies this interface implicitly if it defines the matching method. If the adapter needs AI request/event types, it may import `ai`; the parent `ai` package must not import the concrete adapter in return. Otherwise Go would reject the import cycle.

```text
cmd/api ──imports──> ai
   │                  ▲
   └──imports──> ai/openai ──imports shared AI types if needed──┘
```

The composition root can eventually construct OpenAI, Anthropic and Google adapters and pass a collection into the AI service when runtime provider selection is required. Do not build a provider registry before that need is real. Apply the same principle to `storage/s3` and `auth/workos`.

Illustrative startup sequence (not a copy-paste implementation; actual constructors, error handling and lifecycle must be implemented and verified):

```go
cfg := config.Load(/* ... */)
pool := database.New(/* ... */)
// Handle startup errors and arrange cleanup.

objects := s3.New(/* ... */)
identity := workos.New(/* ... */)
provider := openai.New(cfg.OpenAIKey)
aiService := ai.NewService(provider)

users := user.NewService(pool)
projects := project.NewService(pool)
credits := usage.NewService(pool)
attachments := attachment.NewService(pool, objects)
chats := chat.NewService(pool, aiService, attachments, credits)

server := httpapi.NewServer(/* explicit services and auth dependencies */)
// Run server; coordinate shutdown of requests, workers, and pool.
```

The exact dependency graph must match real use cases. Avoid importing unused siblings just to mirror this example. WorkOS is the intended identity direction; preserve canonical Lambda UUID identity and verify the existing authentication migration status rather than assuming the provider change has already happened.

## 7. Private persistence packages per domain

This is an adopted architectural choice, not an optional suggestion to use one global `Queries` type. Use pgx v5, pgxpool, sqlc and Goose. Maintain one migration history, a single shared schema, one `sqlc.yaml`, and a separate generated query package for each persistent domain.

Handwritten SQL is centralized under `internal/database/queries/<domain>/`; generated code is nested under the owning domain's `internal/<domain>db/` directory. The latter is intentional: Go restricts imports of an `internal` package to the subtree rooted at the parent of that `internal` directory.

| Import                                      | Result                                    |
| ------------------------------------------- | ----------------------------------------- |
| `chat` → `chat/internal/chatdb`             | Allowed                                   |
| `chat` → `attachment/internal/attachmentdb` | Rejected by Go                            |
| `httpapi` → `chat/internal/chatdb`          | Rejected by Go                            |
| `cmd/api` → `chat/internal/chatdb`          | Rejected by Go                            |
| `chat` → `attachment`                       | Allowed if a deliberate domain dependency |

This is compiler-enforced _import visibility_, not a database security boundary. Code holding a raw pool or transaction could still issue arbitrary SQL; a chat query could deliberately update another domain's table. Enforce query ownership through review, focused checks and behavioral tests. Do not leak private generated types in exported domain signatures, even if Go permits some usage through type inference.

### sqlc configuration

The following is an illustrative complete configuration for the five proposed persistent domains. Verify actual schema compatibility, pinned sqlc version, overrides, paths and naming in the repository. Include only domains that currently have queries.

```yaml
version: "2"
sql:
  - engine: "postgresql"
    schema: "migrations"
    queries: "internal/database/queries/chat"
    gen:
      go:
        package: "chatdb"
        out: "internal/chat/internal/chatdb"
        sql_package: "pgx/v5"
        omit_unused_structs: true

  - engine: "postgresql"
    schema: "migrations"
    queries: "internal/database/queries/project"
    gen:
      go:
        package: "projectdb"
        out: "internal/project/internal/projectdb"
        sql_package: "pgx/v5"
        omit_unused_structs: true

  - engine: "postgresql"
    schema: "migrations"
    queries: "internal/database/queries/attachment"
    gen:
      go:
        package: "attachmentdb"
        out: "internal/attachment/internal/attachmentdb"
        sql_package: "pgx/v5"
        omit_unused_structs: true

  - engine: "postgresql"
    schema: "migrations"
    queries: "internal/database/queries/usage"
    gen:
      go:
        package: "usagedb"
        out: "internal/usage/internal/usagedb"
        sql_package: "pgx/v5"
        omit_unused_structs: true

  - engine: "postgresql"
    schema: "migrations"
    queries: "internal/database/queries/user"
    gen:
      go:
        package: "userdb"
        out: "internal/user/internal/userdb"
        sql_package: "pgx/v5"
        omit_unused_structs: true
```

Run `sqlc generate` from the API module using the repository's pinned tooling command. All domains analyze the same schema and use the same pool. No per-domain database, Go module, migration tree, or generation script is needed.

Domain constructors initialize their own private query implementation from the shared pool:

```go
// chat/service.go (illustrative; use actual module path and dependencies)
package chat

import (
    "github.com/jackc/pgx/v5/pgxpool"
    "lambda/internal/chat/internal/chatdb"
)

type Service struct {
    pool    *pgxpool.Pool // Needed here if this domain initiates transactions.
    queries *chatdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
    return &Service{
        pool:    pool,
        queries: chatdb.New(pool),
    }
}
```

An attachment service constructs `attachmentdb.New(pool)` similarly. The composition root cannot import these generated packages and does not need to do so. Keep only dependencies that an implementation actually uses.

### Repositories, query ownership and generated types

Use generated query methods directly inside the owning domain by default. Do not create handwritten repositories that merely forward every parameter to sqlc. Use a private `store.go` or small consumer-defined query interface when complex persistence behavior, error translation, dependency narrowing, or a practical test seam warrants one. Do not turn the shared database package into a central application repository layer.

Cross-domain reads and joins are allowed when justified by correctness, authorization or efficiency, for example a chat query joining projects to verify workspace access. Do not turn efficient joins into multiple service calls just for architectural purity. Cross-domain writes must respect the owning domain's invariants and use an explicit transaction owner. Review cascades and other schema-level side effects as part of ownership, not as loopholes to bypass it. No arbitrary raw SQL in HTTP handlers or domain files to circumvent sqlc.

Separate generation may produce distinct Go types for the same PostgreSQL table. `chatdb.Project` and `projectdb.Project` are different named types. This is acceptable; they are private persistence representations. Use `omit_unused_structs` and narrow query projections where useful. Do not introduce a global models package just to deduplicate generated structs. Expose appropriate domain values to other domains; use public HTTP DTOs when wire semantics differ. Never let schema changes silently redefine the frontend contract.

### Adding a new persistent domain

Create the owning domain package only after it meets the package creation criteria. Place its handwritten SQL in `database/queries/<domain>/`, add one `sqlc.yaml` generation entry targeting `<domain>/internal/<domain>db/`, and regenerate. Add necessary schema migrations to the existing Goose history, not a separate domain history. Update the ownership map and architecture checks.

## 8. Cross-domain transactions

Separate sqlc packages do not imply separate PostgreSQL transactions. Each generated `Queries` object can bind to the same `pgx.Tx` through `WithTx` (or an equivalent generated constructor accepting that transaction).

The initiating application operation owns the business intent and transaction lifecycle. Other participating domains expose narrow transaction-aware operations that apply their own invariants using transaction-bound private queries. They must not start or commit independent transactions for work that belongs to the caller's atomic operation.

Use ordinary pgx transaction primitives, including `pgx.BeginFunc` or `BeginTxFunc` where appropriate. Do not introduce a generic Unit of Work framework just to wrap existing functionality. Explicit `pgx.Tx` parameters are an intentional and acceptable PostgreSQL dependency for cross-domain operations requiring atomicity. They are trusted internal APIs, not a way to mechanically prevent participants from calling `Commit`; document and test the rule.

Illustrative example, not a prescribed product change: if the established message/attachment/credit semantics require all three to succeed together, chat may coordinate them like this (method names and transaction scope must be validated against the repository):

```go
err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
    q := s.queries.WithTx(tx)
    // q is private chatdb.Queries bound to this transaction.
    // Use it for the chat-owned operation, not s.queries bound to the pool.
    message, err := q.CreateMessage(ctx, params)
    if err != nil {
        return err
    }
    if err := s.attachments.AssociateTx(ctx, tx, userID, message.ID, ids); err != nil {
        return err
    }
    return s.usage.ReserveTx(ctx, tx, userID, reservation)
})
```

The attachment and usage methods each call their own `s.queries.WithTx(tx)` internally. The example does not require exporting any private generated type. Real code must use the correct domain IDs, validation order, authorization, result handling and error semantics. A participant must never fall back to pool-bound reads or writes for operations that depend on uncommitted transaction state.

Rules:

- One initiating operation owns begin/commit/rollback; return participant errors to the owner.
- Avoid nested independent transactions, transaction objects in context values, hidden implicit transaction state, and concurrent queries on one transaction unless explicitly supported and justified.
- Verify cancellation and rollback/cleanup behavior against the pinned pgx version; ensure cleanup is bounded and connections are not leaked even on cancellation.
- Use database constraints, atomic conditional writes, locks or isolation levels as needed for invariants. Transactions alone do not eliminate lost updates, check-then-act races or deadlocks.
- Establish consistent lock acquisition order where competing operations touch the same resources. Retry only well-defined transient conflicts and only where operation semantics permit it.
- Never hold a transaction open across long-running model inference, SSE streaming, or unnecessary external calls. For external effects, use short transactions plus explicit failure/reconciliation, idempotency and reservation/settlement policy as appropriate.
- Preserve existing usage consumption and retry/edit/rollback semantics; do not silently change billing during restructuring.
- Test cross-domain rollback, concurrent accounting, ownership and actual PostgreSQL behavior.

## 9. Dependency policy

Dependencies are explicit and acyclic. Package boundaries are not a requirement to prohibit all sibling-domain calls.

| Rule                                                                                    | Policy                                                                       |
| --------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------- |
| `cmd/api` wires domains and infrastructure                                              | Allowed                                                                      |
| `httpapi` calls domain services and auth                                                | Allowed                                                                      |
| `httpapi` directly queries PostgreSQL or imports provider SDKs                          | Forbidden                                                                    |
| Domain imports HTTP transport or middleware                                             | Forbidden                                                                    |
| Domain imports its private generated queries                                            | Allowed                                                                      |
| Domain imports another domain's private queries                                         | Rejected by Go                                                               |
| Chat uses attachment or usage public capabilities                                       | Allowed when justified                                                       |
| Infrastructure imports application domains                                              | Forbidden; provider adapters may import their owning integration's contracts |
| Parent AI/storage/auth integration imports its concrete adapter that imports the parent | Forbidden; composition root wires both                                       |
| Domain mutates another domain's data arbitrarily                                        | Forbidden                                                                    |
| Circular package dependencies                                                           | Rejected by Go                                                               |
| Next.js imports Go internals or accesses PostgreSQL directly                            | Forbidden                                                                    |

If a cross-domain operation creates a dependency cycle, identify the operation's true owner. Prefer moving the coordination to the appropriate initiating domain or a narrowly scoped workflow when genuinely needed. Do not introduce a generic shared package, global event bus or arbitrary interface layer to hide the cycle. For project deletion and other broad lifecycle operations, explicitly define ownership and transaction/cascade semantics.

## 10. Concurrency, lifecycle and idiomatic implementation

A good folder tree does not guarantee a good concurrent Go application. Services are generally long-lived shared instances; their methods may be called concurrently.

| Area                       | Required convention                                                                                        |
| -------------------------- | ---------------------------------------------------------------------------------------------------------- |
| Request-specific state     | Local variables and explicit parameters, not mutable service fields                                        |
| Shared service state       | Immutable where practical; otherwise appropriately synchronized                                            |
| Context                    | Pass `context.Context` explicitly, usually first; do not store request contexts on long-lived structs      |
| Cancellation and deadlines | Propagate across HTTP, database and provider operations; define any intentionally detached work explicitly |
| Goroutines                 | Explicit ownership, exit condition, cancellation and error handling                                        |
| Channels                   | Clear sender/receiver and close responsibility; no send on closed channel                                  |
| Queues                     | Bounded capacity and documented overload/backpressure behavior                                             |
| Parallel work              | Limit concurrency where resource usage requires it                                                         |
| Database                   | Shared concurrency-safe `pgxpool.Pool`; do not share a single connection across concurrent requests        |
| SSE                        | One coordinated writer, checked writes/flushes, no writes after handler exits                              |
| Background workers         | Explicit startup, supervision and shutdown                                                                 |
| Server shutdown            | Stop admission, drain or cancel streams and workers within a defined deadline, then release dependencies   |
| Verification               | Race detector and concurrent regression tests for critical operations                                      |

Do not add goroutines, channels, worker pools, atomics or locks merely because Go supports them. Use the simplest correct execution model. Avoid unbounded goroutine creation or buffering; slow clients must not cause uncontrolled resource growth. Decide whether provider work stops or persists after a disconnect based on Lambda's established product semantics, not a generic cancellation assumption.

Use ordinary Go naming, `gofmt`, consistent import formatting, explicit error handling and wrapping with `%w`, and `errors.Is`/`errors.As` as appropriate. Do not use panic for ordinary application errors. Prefer explicit initialization over hidden `init()` side effects. Clean up resources with `defer` where appropriate. Use structured logs and preserve privacy: do not default-log complete prompts, responses, credentials or sensitive attachment content. Use generics and struct embedding only where they clarify real behavior, not to recreate inheritance or generic framework layers.

## 11. Public API and frontend boundary

Retain the earlier Lambda migration's useful contract-driven boundary: Next.js owns rendering, SSR, UI behavior and TanStack Query; Go owns application operations and persistence. Use REST for normal operations and SSE for browser-facing model streaming. Preserve generated TypeScript client and query mechanics via the established OpenAPI/Kubb pipeline where compatible. Generate mechanics; handwrite application policy.

Choose and document a single authoritative OpenAPI generation direction based on the current implementation and tooling (contract-first or code-first). Do not maintain equivalent handwritten contracts in both languages. The precise Go OpenAPI tool and direction are not finalized by this document. Validate request decoding, response serialization, stable operation IDs, errors, dates, nullable fields and streaming events; generated database structs must not accidentally dictate public API shape.

Keep resource ownership checks at the Go API/domain boundary. Frontend route gating is not security enforcement. Separate authentication (who is the caller) from authorization (may they do this). Maintain canonical Lambda user IDs rather than provider IDs as persistence ownership keys. Ensure identity mapping, cookie/token/origin handling and provider integration match verified current WorkOS or transitional implementation requirements.

## 12. Deterministic feature placement examples

The following table names likely edit locations, not mandatory edits. An existing operation may require no new route, schema, or generated code.

| Feature                 | HTTP                                                  | Domain                                                    | SQL source                                               | Other                                                                         |
| ----------------------- | ----------------------------------------------------- | --------------------------------------------------------- | -------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Edit message            | `httpapi/chat_message.go` (or `chat.go` if not split) | `chat/message.go`                                         | `database/queries/chat/message.sql`                      | `chat/message_test.go`; contract if changed                                   |
| Branch chat             | `httpapi/chat.go`                                     | `chat/branch.go` if substantial, otherwise `chat/chat.go` | `database/queries/chat/chat.sql` or relevant message SQL | Branch/isolation tests; contract                                              |
| Add message reaction    | `httpapi/chat_message.go`                             | `chat/message.go`                                         | `database/queries/chat/message.sql`                      | Migration only if schema changes                                              |
| Upload attachment       | `httpapi/attachment.go`                               | `attachment/upload.go`, `validation.go`                   | `database/queries/attachment/attachment.sql`             | Storage adapter only if new capability needed                                 |
| Attach file to message  | Chat handler                                          | `chat/message.go` coordinates `attachment`                | Each owning domain's SQL                                 | Shared transaction if atomicity requires it                                   |
| Stream completion       | `httpapi/chat_completion.go`                          | `chat/completion.go`, `context.go`                        | Chat SQL as needed                                       | `ai/` for provider mechanics; `usage/` for accounting                         |
| Add Anthropic provider  | No new endpoint by default                            | `ai/anthropic/`                                           | None by default                                          | Provider contract only if needed; `config/`, `cmd/api`, adapter tests         |
| Reserve usage credits   | Existing usage/chat handler as applicable             | `usage/credits.go`, `accounting.go`                       | `database/queries/usage/usage.sql`                       | Concurrency/idempotency tests                                                 |
| Change attachment limit | Transport if affected                                 | `attachment/`                                             | None by default                                          | `constants/attachment.go` if genuinely shared; contract and tests if affected |
| Add schema field        | If API changes                                        | Owning domain                                             | Owning SQL source                                        | Goose migration; regenerate affected domains                                  |

For every SQL change, regenerate from `sqlc.yaml`; never edit `*.sql.go` or other generated files manually. For every public API change, update its authoritative source and regenerate/check the frontend client.

## 13. Testing and architectural enforcement

Colocate standard Go tests with the implementation. Use same-package tests when private behavior needs testing and external-package tests where public contracts benefit from independent verification. Prefer table-driven tests when they improve clarity, not as a mandatory style. Test real behavior rather than mocking every internal method. Add actual PostgreSQL integration tests for constraints, transactions, authorization queries and concurrent behavior where mocks cannot establish correctness.

Preserve existing regression coverage during migration, particularly resource ownership, cross-user/chat isolation, message edits/retries, history invalidation, usage consumption, attachment access, cancellation, timeouts, provider failures and stream terminal events. Verify generated-code reproducibility, API compatibility, and TTFT/local overhead under representative workloads before making performance claims.

### Enforcement levels

1. **Go toolchain:** nested `internal/`, unexported declarations, static types and rejection of import cycles. These enforce import and declaration visibility, not semantic domain ownership.
2. **Linting:** pinned golangci-lint with depguard or equivalent targeted rules. Forbid imports of pgx/query packages and provider SDKs from HTTP handlers, forbid domain-to-HTTP dependencies, and constrain concrete SDK imports to their owning adapters and legitimate composition/test locations.
3. **Focused architecture checks:** add inexpensive Go tests or targeted analyzers where import rules cannot express a concrete recurring violation (e.g. generated-output location, unauthorized raw SQL calls, or forbidden legacy dependencies). Do not build elaborate analyzers before simpler enforcement is shown insufficient. Kubernetes import-boss is a reference, not a mandatory dependency.
4. **Behavioral verification:** tests for transaction boundaries, domain invariants, security, concurrency and protocol correctness. The compiler cannot prove these properties.
5. **Documentation:** this ownership map is authoritative; `AGENTS.md` points to it and supplies concise task instructions. Keep decisions and the actual layout synchronized.

Do not confuse `go test -race` with a proof of race freedom; it detects races in exercised execution paths. Do not claim static analysis can always infer product ownership from SQL or determine where arbitrary business logic belongs. Review such decisions explicitly.

### Choosing test techniques

Pick techniques from a feature's real failure modes; no feature needs all of them. Write them when the production code exists, never as scaffolding for planned features.

| Feature characteristics                                         | Expected tests                                                                |
| --------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Ordinary CRUD                                                   | Unit and PostgreSQL integration tests                                         |
| Parsers, decoders, complex input validation                     | Native Go fuzz test (`FuzzXxx`) that checks the rules, not just for panics    |
| Accounting and other numeric invariants; complex business rules | Rapid property test (`rapid.Check`)                                           |
| Stateful workflows                                              | Stateful Rapid property (`rt.Repeat`) comparing the system with a small model |
| Concurrent operations                                           | Concurrent tests against real PostgreSQL, plus the race detector              |
| Components owning goroutines, timers or shutdown                | Lifecycle tests; `testing/synctest` for time and cancellation; goleak         |
| Replacement or optimised algorithms                             | Differential test against the replaced implementation                         |
| Security-sensitive behaviour                                    | Negative tests, plus fuzz or property tests of the accept/reject rule         |

Coming features that will need these include SSE streaming and event normalization, AI provider adapters, context-window management, message edit/retry/branch, attachment validation, Credit reservations, settlement and refunds, and background processing.

Conventions:

- Tests stay in their package. Name a separate file only when it is large enough to deserve one (`credits_property_test.go`, `config_fuzz_test.go`).
- A fuzz target's seeds go in `f.Add`; regression inputs the fuzzer finds go in the package's `testdata/fuzz/FuzzXxx/` and are committed. `go test` replays both, so every CI run covers them. The nightly workflow (`.github/workflows/nightly-fuzz.yml`) discovers `Fuzz` functions itself; adding one needs no other change. Fuzz targets must not need network services or credentials.
- A property's oracle states the rule in a few lines; it must not copy the implementation. Database-backed properties share one `databasetest.New` database across cases and isolate each case with fresh identifiers. Keep each property to a few seconds; Rapid runs 100 cases by default (`-rapid.checks` overrides it). Stateful properties against the database cost the most: compare the full state once per sequence where a wrong step leaves a lasting difference.
- Packages whose code or tests start goroutines (HTTP serving, pools, the JWKS refresh) call `goleak.VerifyTestMain` in `main_test.go`. Do not add goleak to packages that start none, and do not add ignore options: close what the test started.
- Use `testing/synctest` with an in-memory transport such as `net.Pipe` for timeouts and shutdown, so tests assert exact durations without sleeping. Real sockets and database connections block outside the bubble.
- Database tests fail, rather than skip, when `CI` is set and `TEST_DATABASE_URL` is not.

### CI expectations

Use the repository's canonical, pinned commands. At a minimum, evaluate and establish:

- Formatting (`gofmt` and configured import tooling), lint, and `go vet` as appropriate.
- `go test ./...`, `go test -race -count=1 ./...` on supported CI targets, and meaningful PostgreSQL integration tests. The race run is the one that must not reuse cached results; it also runs the property tests, committed fuzz inputs, synctest and goleak checks.
- Active fuzzing runs nightly per default-branch revision, not on every pull request.
- Go API build, frontend typecheck/build and relevant frontend tests.
- Deterministic sqlc generation; verify a clean generated diff and ensure new generated files are not silently omitted.
- Migration validation against a fresh database and representative upgrades; test rollback where supported by migration policy.
- OpenAPI/client generation and drift checks.
- Dependency/architecture checks and removal of obsolete migration dependencies when no longer used.

Record exact commands, actual pass/fail results, and environment limitations. Never report a test as passed if it was not run.

## 14. Agent workflow and migration discipline

For every task:

1. Read this document, applicable `AGENTS.md`, current changes, relevant ADRs and implementation/tests.
2. Identify the owner using the placement algorithm and table. Search for an existing capability file before creating a new one.
3. Determine the required contract, authorization, persistence, transaction and concurrency changes.
4. Implement the smallest coherent change, preserving behavior and established naming. Research official docs and production code when uncertain about Go or dependency conventions.
5. Add regression tests; regenerate affected artifacts; run relevant checks.
6. Review the diff for unnecessary wrappers, duplicate policy, stale code, dependency violations and migration regressions.
7. Update architecture documentation if a legitimate new package or convention is adopted. Explain deviations and tradeoffs explicitly.

For migration work, move → verify → switch callers → delete obsolete implementation. Do not leave parallel implementations or compatibility shims once they are unnecessary. Do not combine unrelated product redesigns with structural work without justification. Finish in-scope changes now when feasible; only defer work blocked by a concrete dependency or requiring a separate authorized product decision.

Reject by default: mandatory per-entity repositories, one interface per struct, speculative empty packages, generic utility junk drawers, arbitrary file size thresholds, DI frameworks, hidden globals, generic Unit of Work frameworks, CQRS/event sourcing, internal gRPC between ordinary domains, microservices, speculative queues, and premature Rust extraction. None is prohibited forever; require evidence of actual benefit before adoption.

### Recommended concise AGENTS.md integration

The following is a starter section to merge into the existing agent instructions rather than replacing unrelated repo-wide requirements:

```markdown
## Go backend architecture

Read `apps/api/ARCHITECTURE.md` (resolve relative to repository root) before modifying the Go backend. It is the canonical package ownership and feature placement guide.

- HTTP handlers: `internal/httpapi/<domain>.go` or `<domain>_<capability>.go`.
- Product behavior: the owning domain package; chat owns messages, completion policy and title generation; project stores the name. Attachment is a separate domain.
- Handwritten SQL: `internal/database/queries/<domain>/`; generated sqlc: `<domain>/internal/<domain>db/`. Never edit generated code or bypass another domain's persistence invariants.
- Wire external adapters and services in `cmd/api`. Use explicit dependencies and keep request state local.
- Share a transaction across participating domains when atomicity is necessary. No long-lived transactions across inference or streams.
- Extend existing files by default. Justify new packages, avoid speculative abstractions, and update the architecture ownership map when a convention changes.
- Colocate tests and run the relevant generation, lint, test, race and build checks. Preserve public behavior and report actual results, blockers and deviations.

Verify implementation and dependencies against the current repository and official sources. Push back on changes that add needless ceremony, violate ownership, or weaken correctness. Do not defer feasible in-scope work solely to a future story.
```

## 15. Tradeoffs, open implementation decisions and validation

This document consolidates the architecture chosen in the design discussion. It is not a report of an inspected Go working tree, executed generation, or successful migration.

- Separate sqlc packages generate additional files and sometimes duplicate persistence models; this is accepted in exchange for tighter import boundaries. Do not add a shared model layer to remove harmless duplication.
- Centralized SQL source files and HTTP handlers are deliberate choices for deterministic discovery. Feature-local SQL and HTTP are also viable Go designs, but they are not the Lambda default. Subdivide large files consistently before introducing new packages.
- Nested `internal/` prevents unauthorized imports, not raw SQL access or domain invariant violations. Enforce those separately.
- Explicit `pgx.Tx` participation is a deliberate pragmatic coupling to PostgreSQL, not a generic repository abstraction. Validate the exact API, rollback behavior and product transaction requirements with real code and tests before finalizing the convention.
- The target includes WorkOS, S3 and multiple model providers as applicable; their presence in the tree does not assert that they have already been implemented. Do not scaffold unused providers or domains.
- The exact Go HTTP/router and OpenAPI tooling, contract generation direction, migration/backfill strategy, dependency versions and operational timeout settings must be checked in the current repo. The examples intentionally omit actual module paths and production-specific constructor details.
- This architecture does not establish a measured latency, throughput, cost or scalability gain over Fastify. Benchmark the application, especially streaming and concurrent workloads, before claiming an improvement.

## 16. Reference material for verification

These are the official sources and production repositories used as architectural references in the design discussion. Recheck current versions and actual code when making implementation decisions; none mandates Lambda's exact tree.

- Go module layout: <https://go.dev/doc/modules/layout>
- Go package design: <https://go.dev/blog/organizing-go-code> and <https://go.dev/blog/package-names>
- Go code review guidance: <https://go.dev/wiki/CodeReviewComments>
- Go internal package rules: <https://pkg.go.dev/cmd/go#hdr-Internal_Directories>
- Context conventions: <https://go.dev/blog/context-and-structs>
- Go race detector: <https://go.dev/doc/articles/race_detector>
- Google Go style: <https://google.github.io/styleguide/go/>
- Uber Go style: <https://github.com/uber-go/guide>
- Grafana: <https://github.com/grafana/grafana> (domain-oriented services and contributor conventions)
- Mattermost: <https://github.com/mattermost/mattermost/tree/master/server/channels> (messaging, attachment/file ownership, transport and store separation)
- Kubernetes import-boss: <https://github.com/kubernetes/kubernetes/tree/master/cmd/import-boss> (enforceable package boundaries)
- Unkey: <https://github.com/unkeyed/unkey> (Go service organization and API infrastructure)
- sqlc configuration: <https://docs.sqlc.dev/en/latest/reference/config.html>
- sqlc transactions: <https://docs.sqlc.dev/en/latest/howto/transactions.html>
- pgx and pgxpool: <https://github.com/jackc/pgx>
- Goose: <https://github.com/pressly/goose>
- golangci-lint: <https://golangci-lint.run/>
- Next.js backend-for-frontend guidance: <https://nextjs.org/docs/app/guides/backend-for-frontend>
- Kubb: <https://kubb.dev/>

**Final principle:** Lambda should be strict enough that a developer or AI agent knows where new functionality belongs and cannot easily bypass package boundaries, while remaining simple enough that implementing a feature is an ordinary Go programming task rather than an architectural ceremony.
