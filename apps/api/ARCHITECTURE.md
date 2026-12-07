# Lambda Go Backend Architecture

Ownership and placement guide for `apps/api`. `.golangci.yml` (depguard, forbidigo, revive,
sloglint, containedctx, gochecknoglobals, gochecknoinits) and Go's `internal/` rule enforce
the import boundaries and coding conventions; this file covers what they cannot.

Be strict about ownership and dependency direction, flexible inside those boundaries. Do not
create empty packages, interfaces or files for a target layout. If a rule here conflicts with
correctness or the current code, raise it with evidence instead of silently deviating.

## 1. Lambda decisions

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

## 2. Placement

1. HTTP request/response behavior: `httpapi/<domain>.go` or `<domain>_<capability>.go`.
2. Product decision, invariant, authorization check or use case: the owning domain package.
3. SQL statement: `database/queries/<owning-domain>/<resource>.sql`.
4. Schema change: a new Goose migration in `migrations/`; one history for all domains.
5. External inference, object storage, identity verification or configuration: `ai/`,
   `storage/`, `auth/` or `config/`.
6. No existing owner fits: justify a new cohesive package and update this file first.

| Package      | Owns                                                                                                                                           | Does not own                                                |
| ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------- |
| `httpapi`    | Routes, request decoding, HTTP validation, status/errors, response serialization, SSE protocol, transport middleware                           | Product decisions, accounting, provider execution           |
| `chat`       | Chat and Message lifecycle, edit/retry/branch, completion policy, Chat context, title generation, Chat authorization and orchestration         | Byte storage, independent file lifecycle, provider protocol |
| `project`    | Project Workspace lifecycle, name and title finalization, settings, project authorization and project rules                                    | Internal Chat operations                                    |
| `attachment` | Upload/finalization, file metadata, file validation, ownership, retrieval authorization, retention, cleanup, attachment association invariants | Chat history policy, physical storage protocol              |
| `usage`      | Credits, reservations, settlement, idempotent accounting                                                                                       | HTTP abuse prevention, provider wire-format decoding        |
| `user`       | Canonical Lambda User identity and account lifecycle                                                                                           | External session verification                               |
| `auth`       | External identity verification, session/token mechanics, authenticated principal                                                               | Resource-specific authorization, account business policy    |
| `ai`         | Provider invocation, routing, streaming normalization, model capabilities, provider usage metadata                                             | Chat history mutation, Credit accounting policy             |
| `storage`    | Object storage and byte-level operations                                                                                                       | Attachment product policy, ownership, file limits           |

A table, foreign key, route prefix or endpoint is not a package boundary. Attachments are a
separate domain because they have an independent lifecycle (upload, validation, storage,
access, cleanup); `chat` owns when they enter Chat history. Messages, edits, retries, titles
and completions share the Chat lifecycle and its consistency rules, so they stay in `chat` as
capability files (`message.go`, `completion.go`). Extend an existing owner by default; split
only when an independently meaningful capability emerges, never for file length. Name files
by capability, never `helpers`, `utils`, `common`, `types`, `models` or `manager`.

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

## 3. HTTP and SSE

Keep completion endpoints in `httpapi/chat_completion.go`, apart from ordinary Chat CRUD: SSE
needs headers, event framing, flushing, disconnects, deadlines and errors after headers are
committed. Transport validation checks request shape; domain validation enforces product rules
for every caller. The SSE split:

- `httpapi/chat_completion.go`: HTTP/SSE protocol, flushing, client write errors and disconnect propagation.
- `chat/completion.go`: completion lifecycle, persistence, usage coordination, cancellation and failure policy.
- `ai/`: provider stream decoding, normalization and provider-specific errors.

Validate before committing headers; map post-header failures to the stream error protocol, not
a JSON response. Do not silently change client event semantics during migration. Generated
database structs must not dictate public API shape. Ownership checks belong at the Go API and
domain boundary, keyed by canonical Lambda User IDs, never provider IDs.

## 4. Persistence and transactions

Use generated sqlc queries directly in the owning domain; no handwritten repositories that
forward every parameter. Nested `internal/` restricts imports, not SQL: a query can still
touch another domain's table. Cross-domain reads and joins are fine when correctness,
authorization or efficiency justifies them; cross-domain writes must go through the owning
domain's operation. Do not leak private generated types in exported signatures, and do not add
a shared models package to deduplicate generated structs (`chatdb.Project` and
`projectdb.Project` may coexist).

The initiating operation owns begin/commit/rollback. Participating domains expose narrow
`...Tx(ctx, tx, ...)` operations that bind their own queries with `WithTx(tx)`, never start or
commit their own transaction, and never fall back to pool-bound queries for state that depends
on the uncommitted transaction. No Unit of Work framework, transactions in context values, or
concurrent queries on one transaction. Transactions alone do not prevent lost updates,
check-then-act races or deadlocks: use constraints, conditional writes and the lock order
above. Never hold a transaction across inference, streaming or other slow external calls. Do
not silently change billing semantics while restructuring.

If a cross-domain operation would create an import cycle, move it to its true initiating owner
instead of adding a shared package, event bus or interface layer.

## 5. Concurrency and lifecycle

Services are long-lived and called concurrently. Keep request state in locals and parameters,
never in service fields. Every goroutine has an owner, exit condition, cancellation and error
handling; every channel has a clear closer; queues are bounded with defined overload
behavior. SSE has one writer and no writes after the handler returns. Shutdown stops
admission, drains or cancels streams and workers within a deadline, then releases
dependencies. Add goroutines, channels, worker pools or locks only when the simplest correct
model needs them. Whether provider work continues after a disconnect is a product decision.
Never log complete prompts, responses, credentials or attachment content.

## 6. Choosing test techniques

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

- A fuzz target's seeds go in `f.Add`; inputs the fuzzer finds go in the package's
  `testdata/fuzz/FuzzXxx/` and are committed. The nightly workflow discovers `Fuzz` functions.
  Fuzz targets must not need network services or credentials.
- A property's oracle states the rule in a few lines; it must not copy the implementation.
  Database-backed properties share one `databasetest.New` database and isolate each case with
  fresh identifiers. Keep each property to a few seconds.
- Packages whose code or tests start goroutines call `goleak.VerifyTestMain` in
  `main_test.go`; packages that start none do not. Never add ignore options: close what the
  test started.
- Use `testing/synctest` with an in-memory transport such as `net.Pipe` for timeouts and
  shutdown. Real sockets and database connections block outside the bubble.

## 7. Migration discipline

Move, verify, switch callers, then delete the obsolete implementation; leave no parallel
implementations or shims. Reject by default, unless evidence shows real benefit: per-entity
repositories, one interface per struct, speculative packages, DI frameworks or service
locators, provider registries before a second provider, CQRS or event sourcing, internal gRPC
or network services between domains, speculative queues, and premature Rust extraction.
