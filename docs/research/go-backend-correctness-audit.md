# Go Backend Correctness, Concurrency and Maintainability Audit

- Date: 2026-12-07
- Scope: the uncommitted GO-06 work on branch `go-migration` (chat, project, usage domains;
  migrations 00004–00008; ADRs 0007 and 0008), against an external review's hypotheses.
- Environment: Windows 11, Go 1.27.4, PostgreSQL 17.12 (Docker, `deadlock_timeout = 1s`,
  `default_transaction_isolation = read committed`), pgx v5.13.0, huma v2.41.0, sqlc 1.31.1.
  Race tests ran in a `golang:1.27` Linux container against the same database (the Windows
  host has no C compiler, which `-race` needs).

## 1. Executive summary

The external review's central concerns were mostly real, but their severity was overstated:
no finding loses money, double-charges a Credit, leaks another User's data, or corrupts
history. Seven concerns were reproduced as failing tests against the unchanged code, then
fixed with small, local changes; each fix is covered by a regression test that failed before
it. One measured performance problem (pool sizing) is a deployment configuration item. The
remaining concerns are either disproven, design risks for GO-08, or style preferences.

| #   | Finding                                                                            | Class                           | Severity       | Status                  |
| --- | ---------------------------------------------------------------------------------- | ------------------------------- | -------------- | ----------------------- |
| F1  | pgxpool's default of max(4, NumCPU) connections lets one User's burst stall others | PERFORMANCE ISSUE               | Medium         | Open: config decision   |
| F2  | Reusing an expired Idempotency-Key deadlocks with a Workspace delete               | CONFIRMED                       | Low–Medium     | Fixed                   |
| F3  | Text containing NUL (`\u0000`) reaches PostgreSQL and returns 500                  | CONFIRMED                       | Low–Medium     | Fixed                   |
| F4  | `project_workspaces.updated_at` moves backward; sidebar lists a Workspace twice    | CONFIRMED                       | Low            | Fixed                   |
| F5  | Chat history read straddles a concurrent edit or delete                            | CONFIRMED                       | Low            | Fixed (and 2.3× faster) |
| F6  | Credit-spending routes return an undeclared 409; rename's contract is stale        | CONFIRMED                       | Low            | Fixed + contract test   |
| F7  | `DefaultName` can exceed `MaxNameChars` (up to 10,000 characters)                  | CONFIRMED                       | Low            | Fixed                   |
| F8  | Duplicate inference for one generation; GO-08 persistence lock order               | DESIGN RISK                     | High for GO-08 | Requirements below      |
| F9  | Idempotency retention, replay of edited content, delayed start after delete        | CONFIRMED (documented behavior) | Low            | Documented in ADR 0008  |
| F10 | Keyed requests cost six extra statements                                           | Measured; not material          | —              | No change               |
| F11 | Two tests did not exercise what they claimed                                       | CONFIRMED                       | Low            | Fixed                   |
| F12 | `inTx`/`once`/`changeHistory` layering; positional same-typed parameters           | STYLE PREFERENCE                | —              | Optional                |

**Merge blockers:** none remain in this branch's code after the fixes. **Deployment blocker:**
set the pool size explicitly (F1) before production traffic. **GO-08 blockers:** the
generation claim and persistence lock order in §6 must be designed in, not added later.

**Production-readiness recommendation:** the GO-06 backend is ready to merge with these
fixes. It is ready for production once F1 is configured. GO-08 must not ship without the
claim/lease and lock-order requirements in §6.

## 2. Method

Every concern was treated as a hypothesis. For each one I read the code and SQL, stated the
invariant, and tried to build a deterministic reproduction against real PostgreSQL that
fails on the unchanged code. Interleavings are forced, not hoped for:

- `databasetest.WaitUntilBlockedBy` (new) polls `pg_stat_activity` with `pg_blocking_pids`
  until a second session is provably waiting on a lock the first holds, then the test
  performs the next step. No test relies on a sleep to order operations.
- Where production code runs several statements without a hook between them, the test holds
  an `ACCESS EXCLUSIVE` table lock so the production read blocks at an exact statement.
- Regression tests call production queries (`TouchTx`, `Rename`, `Send`, `Messages`), not SQL
  that restates the desired behavior.

Every "CONFIRMED" below was observed failing before its fix and passing after it. Each new
interleaving test then passed 25 consecutive runs (`-count=25`).

## 3. Findings

### F1. Pool sizing: one User's send burst stalls every other request (PERFORMANCE ISSUE)

- **Concern:** connection pool saturation (review §10).
- **Code:** `internal/database/database.go` `Open` calls `pgxpool.New(ctx, databaseURL)` with
  no size. pgx's `ParseConfig` then uses `max(4, runtime.NumCPU())` unless the URL has
  `pool_max_conns` (pgx `pgxpool/pool.go`, `defaultMaxConns = 4`).
- **Mechanism:** a Credit-spending change holds its pool connection for its whole transaction,
  including while it waits at lock step 4 for the same User's other changes (the
  `credit_usage` row). On a 1–2 vCPU container the pool has 4 connections, so 4 concurrent
  sends by one User occupy all of them and every other request waits in `pool.Acquire`.
- **Evidence** (`BenchmarkReadsDuringOneUsersSendBurst`, one User sending from 8 Chats while
  another User reads a history of 1 Message, local database):

  | Pool size | Reader p50 | Reader p99 | Reader p99.9 |
  | --------- | ---------- | ---------- | ------------ |
  | 4         | 7.49 ms    | 11.46 ms   | 42.0 ms      |
  | 32        | < 0.5 ms   | 0.72 ms    | 1.14 ms      |

  The reader's own work is one statement of about 0.3 ms; the rest is waiting for a
  connection. With network latency the waiting scales with each held transaction's
  duration.

- **Impact:** a fairness problem, not a correctness one. Likelihood is limited by Credits
  (a Free User has 10 per Usage Window), but multiple tabs, a retrying client, or GO-08
  completion requests holding connections make bursts plausible.
- **Options:** (a) set `pool_max_conns` in `DATABASE_URL` per deployment, sized against
  PostgreSQL `max_connections` divided by API replicas; (b) add an explicit config field;
  (c) bound how long a history change may wait for locks (`SET LOCAL lock_timeout` on the
  history transaction), which turns a stall into a 409/503; (d) per-User admission control.
  (a) is a configuration change with no code; (c) changes externally visible behavior.
- **Recommendation:** (a) now, documented in the deployment runbook; revisit (c) with GO-08
  when completions also hold connections. Not implemented here: pool size is a deployment
  decision.

### F2. Reusing an expired key deadlocks with a Project Workspace delete (CONFIRMED, fixed)

- **Concern:** inverted lock dependency through `chat_requests` cascades (review §4).
- **Code (before):** `ClaimChatRequest` was
  `INSERT … ON CONFLICT (user_id, idempotency_key) DO UPDATE SET fingerprint = …, chat_id = NULL, result = NULL, created_at = now() WHERE chat_requests.created_at < now() - 24 h`.
- **Invariant:** every transaction acquires locks in the documented order; no cycle exists.
- **Actual behavior:** a fresh claim inserts a row whose `chat_id` is NULL and uncommitted, so
  a delete's cascade can never find it; that is why lock step 1 was safe. But reclaiming an
  expired record **updates a committed row that still names a Chat**. The request then holds
  that row and waits for the Workspace (`project.HoldTx`). A Workspace delete holds the
  Workspace and its cascade `DELETE FROM chat_requests WHERE chat_id = …` waits for the row:
  a cycle.
- **Reproduction:** `TestAnExpiredKeyRacingItsChatsDeletionDoesNotDeadlock`
  (`internal/chat/request_test.go`). It sends with key `old-key`, expires that record behind
  100 older expired records (so the request's own cleanup batch cannot remove it), holds the
  Workspace `FOR UPDATE` in a second connection, starts the keyed send, waits until it blocks
  on the Workspace, then runs the production delete statement. Before the fix:

  ```text
  delete: <nil>; send: send message: hold project workspace: ERROR: deadlock detected (SQLSTATE 40P01)
  ```

- **Likelihood:** low. The reclaim branch is reached only when an expired record survives the
  request's own cleanup of the 100 oldest expired records (a backlog, or a concurrent cleanup
  holding it), its key is reused, and a delete of the same Workspace overlaps. Impact: one
  request fails with 500 after `deadlock_timeout`; PostgreSQL rolls back the victim, so no data
  is lost.
- **Options:**
  1. Retry on `40P01`. Rejected: it hides the inversion, as the task requires.
  2. Never hold a committed record inside the transaction: delete the request's own expired
     record before the transaction, and make the claim lock (never update) any committed
     record it meets. **Chosen.**
  3. `ON DELETE SET NULL` instead of `CASCADE`. Does not help: it still locks the row, and it
     would keep deleted content.
- **Fix:**
  - `DeleteExpiredChatRequests` (`internal/database/queries/chat/request.sql`), which already
    ran before the transaction, now deletes the request's own expired record as well as the
    oldest 100. Both parts are CTEs with `FOR UPDATE SKIP LOCKED`, so the statement never
    waits and cannot itself deadlock. No round trip is added. `EXPLAIN ANALYZE` on a 1M-row
    table: primary-key and `created_at` index scans, 0.77 ms when deleting 100 rows.
  - `ClaimChatRequest` is now `… ON CONFLICT … DO UPDATE SET fingerprint = chat_requests.fingerprint WHERE false`.
    PostgreSQL locks a conflicting row even when the `DO UPDATE` condition is false (verified:
    a second session's `SELECT … FOR UPDATE NOWAIT` fails while the first holds it), so a
    replay keeps the record locked against a concurrent delete between claim and read, as
    before. A replay takes no further lock, so this cannot form a cycle. **Note:** an external
    process stripped this file's comments during the audit; the reason for `WHERE false` now
    lives only here and in `ARCHITECTURE.md`. Restore a comment on it.
- **Behavior change:** a record that expires between the cleanup and the claim (or whose
  cleanup was skipped because another transaction held it) is replayed rather than run again.
  ADR 0008 now states that replay lasts **at least** 24 hours and that expiry is best-effort.
  No Credit or history semantics change.
- **Regression tests:** the reproduction above, plus `TestAnExpiredKeyRunsTheRequestAgain`
  now inserts a 100-record backlog so it actually exercises the own-key cleanup (F11).

### F3. Text containing NUL is a 500 (CONFIRMED, fixed)

- **Concern:** HTTP, domain and database validation disagree (review §7).
- **Actual behavior:** JSON can encode `\u0000`; Go decodes it into the string; huma's
  `maxLength` and the domain accept it; PostgreSQL `text` cannot store NUL and fails with
  `22021 invalid byte sequence for encoding "UTF8": 0x00`. `httpapi.failure` logs it and
  answers 500. Reachable by any authenticated client on start, send, edit and rename.
  Invalid UTF-8 cannot arrive through JSON (`encoding/json` replaces it with U+FFFD) but can
  from other callers.
- **Reproduction (before):**
  `Start: start chat: create project workspace: ERROR: invalid byte sequence for encoding "UTF8": 0x00 (SQLSTATE 22021)`.
- **Fix:** `validateContent` rejects invalid UTF-8 or NUL with the new `chat.ErrInvalidText`.
  `project.Rename` rejects them with `project.ErrNameInvalid`. Both map to 400, and both are
  checked before any Credit is spent. `SetGeneratedName` cleans provider output
  instead (drops NUL, replaces invalid bytes), because a title is best-effort.
- **Tests:** `TestContentWithANulCharacterIsRejectedWithoutSpending`,
  `TestNamesPostgreSQLCannotStoreAreRejectedOrCleaned`, `TestTextWithANulCharacterIsABadRequest`
  (HTTP).
- **GO-08 note:** provider output stored as an assistant Message needs the same cleaning.

### F4. Workspace activity moves backward (CONFIRMED, fixed)

- **Concern:** `now()` is the transaction start time, so `updated_at` can regress (review §2).
- **Writers of `updated_at`:** `TouchProjectWorkspace` (`project.TouchTx`, last step of every
  history change), `RenameProjectWorkspace`, and the column default on insert (`Start`). The
  automatic title does not touch it.
- **Invariant (ARCHITECTURE.md "Sidebar pages"):** `updated_at` only moves forward, so a
  Workspace active during paging jumps ahead of the cursor and is never listed twice.
- **Actual behavior:** a history change begins, waits for the Chat or Credit lock, and touches
  last with its `BEGIN` time, older than a change that committed meanwhile. Under READ
  COMMITTED an `UPDATE` that waited for a row re-evaluates its target against the newest
  committed version, but `now()` stays the transaction start.
- **Reproductions (before):**

  ```text
  TestActivityNeverMovesBackward: after a rename, an older transaction moved activity back from …58.982038 to …58.975944
  TestActivityNeverMovesBackward: after a touch, an older transaction moved activity back from …58.988967 to …58.988565
  TestActivityNeverMovesBackwardAfterWaitingForATouch: the waiting older transaction moved activity back from …59.087545 to …59.081919
  TestAWorkspaceTouchedByAnOlderTransactionIsNotListedTwice: Workspace a listed on both pages
  ```

  The last test shows the user-visible effect. Page 1 (size 1) lists Workspace `a`. An older
  transaction then touches `a` with an earlier time, which sorts it after the cursor, and page 2
  lists `a` again: a duplicate, which the API description promises never happens. Omissions
  were already allowed by the contract. Ordering errors are bounded by the lock-wait time
  (milliseconds).

- **Options:** `greatest(updated_at, now())` keeps monotonicity but records the transaction
  start, which can misorder two Workspaces by up to one lock wait.
  `greatest(updated_at, clock_timestamp())` (**chosen**) records when the statement ran, after
  any wait, so it tracks commit order closely. `greatest` also protects the row if the
  database clock steps backward (NTP), and because a waiting `UPDATE` re-evaluates
  `updated_at` from the newest committed row, it holds under concurrent updates too (the
  "waiting" test). Precision is microseconds; ties are broken by `id` in the cursor.
- **Tests:** the three tests above use production `TouchTx`/`Rename`/`List`.
  `TestPagingWhileWorkspacesBecomeActive` previously touched rows with handwritten
  `UPDATE … SET updated_at = clock_timestamp()`, the desired behavior rather than production's,
  so it could not catch this; it now calls `TouchTx` (F11).

### F5. Chat history read is not one snapshot (CONFIRMED, fixed)

- **Concern:** `chat.Service.Messages` ran `GetOwnedChat`, `ListMessages` and
  `ListMessageAttachments` as three autocommit statements, each with its own READ COMMITTED
  snapshot (review §5).
- **Reproductions (before):**
  - `TestHistoryReadDuringAnEditIsOneSnapshot`: an edit's truncation commits after the
    Messages were read and before the Attachments were. The result was
    `read 3 Messages, the last with 0 Attachments`, a state that never existed.
  - `TestHistoryReadDuringADeleteIsNeverEmpty`: a delete commits after the ownership check;
    the result was an empty history (`200 []`) instead of 404 or the old history.
- **Comparison** (BenchmarkMessages, 50 Messages; "2 ms RTT" is the delay proxy, §8):

  | Implementation                        | Statements | Local mean | 2 ms RTT p50 | Consistent | Extra code                |
  | ------------------------------------- | ---------- | ---------- | ------------ | ---------- | ------------------------- |
  | Before: 3 autocommit statements       | 3          | 0.75 ms    | 7.26 ms      | No         | —                         |
  | Read-only REPEATABLE READ transaction | 5          | 1.11 ms    | 11.30 ms     | Yes        | `BeginTxFunc` wrapper     |
  | **One statement (chosen)**            | 1          | 0.33 ms    | 3.16 ms      | Yes        | Grouping loop, LEFT JOINs |

  A plain READ COMMITTED transaction would not help: each statement still takes a new
  snapshot. REPEATABLE READ read-only is correct and simplest to read, but costs two round
  trips on the most frequent read. The single statement `ListOwnedChatHistory` joins the
  owned Chat, its Messages and their Attachments; no row means not found. It is consistent
  and faster than the original. No row locks are taken.

- **Plan at scale** (2,010-Message Chat with 503 Attachments in a 1M-Message table): ownership
  via primary key and the `(user_id, updated_at, id)` index, Messages via a bitmap scan of
  `messages_chat_id_position_key`, Attachments hashed; 1.9 ms execution. The planner chose a
  sequential scan of `attachments` because the table held only 503 rows; with a large table
  it will use `attachments_message_id_idx`. Recheck the plan once GO-09 creates real
  Attachment volume.
- **Other multi-statement reads:** `project.List`, `project.Get` and `usage.Status` are single
  statements. Each `changeHistory` read happens under the Chat lock. No similar problem was
  found.

### F6. OpenAPI and runtime contract drift (CONFIRMED, fixed)

- **Audit of every operation** (declared responses after the fix):

  | Operation                                                                                | Runtime statuses                       | Was missing / stale                                                                      |
  | ---------------------------------------------------------------------------------------- | -------------------------------------- | ---------------------------------------------------------------------------------------- |
  | `POST /api/projects`                                                                     | 201, 400, 401, 409, 422, 429, 500      | 409 missing                                                                              |
  | `POST /api/chats/{id}/messages`                                                          | 201, 400, 401, 404, 409, 422, 429, 500 | 409 missing                                                                              |
  | `POST …/edit-and-resend`, `POST …/retry`                                                 | 200, 400, 401, 404, 409, 422, 429, 500 | 409 missing                                                                              |
  | `PATCH /api/projects/{id}`                                                               | 200, 400, 401, 404, 422, 500           | stale 409; summary said "once its automatic title has been set", obsolete since ADR 0007 |
  | `GET /api/projects`                                                                      | 200, 401, 422 (bad cursor), 500        | —                                                                                        |
  | `GET`/`DELETE /api/projects/{id}`, `GET …/messages`, `GET /api/usage`, `GET /api/health` | as declared                            | —                                                                                        |

  422 for a reused key was already declared, because huma adds 422 to every operation with
  input. An invalid key from HTTP is 422 (header pattern) and from other callers
  `ErrInvalidRequestKey` (mapped to 400): consistent for HTTP clients.

- **Prevention:** `declaredStatusesOnly` (in `test/usage_test.go`) wraps the black-box test
  server. It matches each request to its operation in the generated OpenAPI document (a
  `ServeMux` built from the document's paths) and fails the test if the response status is not
  declared. Every existing and future black-box test is now also a contract test. To check it
  catches drift, I temporarily removed 409 from the routes and reran the new 409 test. It
  reported all four routes
  (`POST /api/chats/{chatId}/messages answered 409, which its OpenAPI operation does not declare`, …).
  `TestARepeatOfARequestStillRunningIsAConflict` drives 409 `request-in-progress` on all four
  routes. Generated clients were regenerated (`npm run generate:api`); `SendMessageStatus409`
  etc. now exist, and the web, legacy, client and loadtest typechecks pass.
- **Remaining inconsistencies (not changed, documented):** schema violations are 422 (huma)
  while domain validation failures are 400. A retry of a Message not in the Chat is 400
  `Message not found`, not 404, a legacy-parity choice. JSON Schema `maxLength` counts code
  points (huma uses `utf8.RuneCountInString`) while a JavaScript validator built from it would
  count UTF-16 units, so a client may reject some valid emoji-heavy Messages. None of these
  makes a response undeclared.

### F7. `DefaultName` can exceed `MaxNameChars` (CONFIRMED, fixed)

- `DefaultName` took 10 words with no length limit, so a single 10,000-character word produced
  a 10,000-character name. There is no database constraint on `name`, so it was stored. This
  broke the invariant that manual and generated names (both limited to 100) uphold, and the
  sidebar's layout assumptions.
- **Fix:** a shared `truncateName` (used by `DefaultName` and `SetGeneratedName`) cuts at 100
  code points and trims. Truncation can split a multi-code-point grapheme such as a flag or a
  skin-toned emoji. That is cosmetic only, since the result is valid UTF-8, so no grapheme
  library was added.
- **Test:** `TestDefaultNameFitsTheNameLimit` covers a long word, long words, multibyte text,
  emoji, the exact limit, a cut at a space, and one over. Whitespace-only input keeps "New
  project" (existing test).
- **Database constraint?** A `CHECK (char_length(name) <= 100)` would enforce the rule for
  every writer. It was not added: legacy rows may violate it, and every writer now goes through
  `project`. Consider it, with a migration that truncates, when GO-10 retires the legacy API.

### F8. Generation lifecycle and duplicate inference (DESIGN RISK for GO-08)

GO-08 is not implemented, so nothing here is a bug yet. The current design
(`chats.pending_generation_id`, migration 00008, ARCHITECTURE.md "Generations") provides:

| Guarantee                       | Provided now?                                                                                                                  |
| ------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| At-most-once answer persistence | Yes, by design: persistence clears `pending_generation_id` in the statement that checks it                                     |
| Stale-generation rejection      | Yes: any newer change, even a retry of an unchanged prompt, replaces the ID (tested)                                           |
| Credit accounting consistency   | Yes: one Credit is spent atomically with each generation's creation; replays and rejected changes keep the generation (tested) |
| Duplicate inference prevention  | **No**: two completion requests that read the same ID both call the provider                                                   |
| Generation ownership            | No: nothing records who is answering                                                                                           |
| Crash recovery                  | Partial: a crash leaves the generation pending, so a later request can answer it; nothing bounds a hung attempt                |
| Refund at most once (issue #71) | Not designed: needs per-generation state                                                                                       |
| Exactly-once provider execution | Impossible: a crash after the provider responds but before the commit always re-runs inference                                 |

Scenario analysis with the documented 3-step protocol:

| Scenario                                           | Outcome today/as designed                                                                                                                |
| -------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| Two completion requests, same generation           | Both run inference (double provider cost); one stores its answer, the other is discarded                                                 |
| Delayed completion after a newer send/edit/retry   | If it reads the **current** ID it answers the newer generation, which is correct; a client cannot ask for a specific generation          |
| Worker crash after claiming                        | Nothing was claimed; next request runs                                                                                                   |
| Crash after provider call, before persisting       | Credit spent, no answer, generation still pending; a later request re-runs inference: at-least-once provider execution                   |
| Client disconnects during SSE                      | Issue #71 requires saving the partial answer; persistence is the same conditional statement                                              |
| Multiple API replicas                              | Same as two completion requests: the database decides persistence; nothing prevents duplicate inference                                  |
| Superseded while running                           | Persistence updates no row; the answer is discarded                                                                                      |
| Chat or Workspace deleted while running            | Persistence finds no row; discarded; no refund under current policy                                                                      |
| Replay of an old mutation after a newer generation | Returns the old result; the generation is untouched (tested). Its result carries no generation ID, so the client cannot tell it is stale |
| Provider timeout / ambiguous failure               | Undefined until the refund policy is written (issue #71 comment)                                                                         |

**Options compared:**

1. **Status quo (`pending_generation_id` only).** Correct persistence; duplicate inference and
   refunds unsolved.
2. **Claim state on the Chat row (recommended).** Add `generation_lease_until timestamptz`
   (and, if refunds need it, a terminal-state column). A completion starts with one
   conditional statement:
   `UPDATE chats SET generation_lease_until = clock_timestamp() + $lease WHERE id = $1 AND pending_generation_id = $2 AND (generation_lease_until IS NULL OR generation_lease_until < clock_timestamp()) RETURNING …`.
   Zero rows means another attempt holds it (answer 409 and let the client attach to or wait
   for that stream), the generation was superseded (410/409), or nothing is owed. Persistence
   stays the existing fenced statement. The generation ID is already the fencing token for
   persistence; a separate attempt token adds nothing unless a lease holder must renew its
   lease safely. Lease length = provider timeout plus margin (no heartbeat needed while
   GO-08 runs inference in the request goroutine). A refund, when defined, happens in the same
   statement that clears `pending_generation_id`, so it is at most once by construction.
3. **Dedicated `generations` table.** Justified when history needs per-attempt audit (provider
   request IDs, usage per attempt, refund records), branching (several generations per Chat),
   or analytics. More joins and state for no requirement that exists today.
4. **Durable job / transactional outbox.** Justified only if inference must continue after the
   request ends or the API restarts. Issue #71 says "No job queue: generation runs in the
   request goroutine". Not justified.

Redis, distributed locks or Kafka are unnecessary: the Chat row already serializes everything
that touches a generation.

**GO-08 requirements (must be designed in):**

1. **Lock order for persistence.** The persistence transaction must take locks in the
   documented order: `project.HoldTx` (Workspace `KEY SHARE`) **before** the Chat lock, then
   any Credit refund, then `TouchTx` last. Locking the Chat first and then touching the
   Workspace deadlocks with a Workspace delete (the delete holds the Workspace and cascades to
   the Chat), the same inversion the branch already fixed for sends. Reuse the `changeHistory`
   shape rather than writing a new protocol.
2. **Claim before inference**, as in option 2, so a double-submit or second tab does not double
   provider cost.
3. **Return `generationId`** from start/send/edit/retry, and take it as an input of the
   completion request. A delayed completion for a superseded generation is then rejected
   instead of silently answering the newer one. Replayed results will carry their original
   generation ID, so a replayed client is correctly told its generation is stale.
   This changes the stored result JSON (ADR 0008 "Consequences") and the API.
4. **Clean provider output** for NUL and invalid UTF-8 before storing it (F3).
5. **State the refund policy** per outcome, as the issue #71 comment asks, and make each refund
   the same statement that clears the generation.

### F9. Idempotency semantics and retention (CONFIRMED as behavior; documented)

Verified against the implementation, the existing tests (`internal/chat/request_test.go`), and
the IETF draft:

| Case                                          | Behavior                                                                         | Verdict                                                                              |
| --------------------------------------------- | -------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| Concurrent requests, same key                 | One runs; others wait on the primary key (≤ 3 s), then replay or 409             | Correct (tested)                                                                     |
| Same key, different request                   | 422 `idempotency-key-reused` (SHA-256 fingerprint of operation and arguments)    | Correct (tested)                                                                     |
| Failure before commit                         | Nothing recorded; a retry runs again                                             | Correct (tested); differs from Stripe, which replays errors, deliberately (ADR 0008) |
| Ambiguous commit / disconnect after commit    | The record commits atomically with the change; a retry with the key replays      | Correct by construction                                                              |
| Cross-User keys                               | Keys are scoped by `user_id`                                                     | Correct (tested)                                                                     |
| Invalid key from a non-HTTP caller            | `ErrInvalidRequestKey` before anything runs                                      | Correct (tested)                                                                     |
| Expired key                                   | Deleted before the transaction; runs again (F2)                                  | Fixed                                                                                |
| Replay after edit/truncation                  | Replays the original response, including Message content since edited or deleted | As the draft requires; now documented                                                |
| Deleted Chat/Workspace                        | Records cascade away; a repeat runs again and gets 404                           | Correct (tested)                                                                     |
| Delayed start after its Workspace was deleted | Runs again: new Workspace, new Credit                                            | Confirmed; accepted and documented                                                   |

- **Retention means:** a **minimum** replay window of 24 hours, not a maximum storage time.
  Deletion afterwards is best-effort cleanup piggybacked on keyed traffic. Storage is bounded
  because each keyed request deletes up to 100 expired records for each one it adds.
- **Content after edits:** a `chat_requests.result` may hold Message content that an edit or
  retry later replaced, for 24 hours or until a later keyed request cleans it up. ADR 0001's
  deletion guarantee concerns Workspaces and Chats, which do cascade. If the product decides
  that edits are deletions for privacy purposes, either clear the Chat's stored results in the
  edit/retry transaction (they are already under the Chat lock) or store only IDs and lose
  exact replay. Neither is needed today.
- **Tombstones for deleted starts:** keeping a record after its Workspace is deleted would stop a
  delayed start from spending again. It would also preserve the existence of deleted content
  and needs its own expiry. The scenario requires the creating response to be lost, plus the
  same User deleting that Workspace from elsewhere and then retrying. Not worth it.
- **Stored result shape:** results are domain structs encoded as JSON without tags. Renaming a
  field silently replays zero values for up to 24 hours after a deploy. A golden test of the
  encoded shape would catch it; consider one when GO-08 changes these types.
- **Practice comparison:** Stripe keeps keys for at least 24 hours and replays the first
  response, including errors. AWS's guidance stresses recording the result atomically with
  the side effect. Lambda records atomically in the same PostgreSQL transaction, which is the
  property that matters for Credits.

### F10. Idempotency overhead (measured; not materially significant)

Statements counted by a pgx `QueryTracer` (including `BEGIN`/`COMMIT`):

| Send    | Statements | Local p50 / p99 | 2 ms RTT p50 / p99 |
| ------- | ---------- | --------------- | ------------------ |
| No key  | 9          | 2.50 / 4.25 ms  | 18.98 / 21.86 ms   |
| New key | 15         | 4.09 / 7.50 ms  | 31.31 / 35.47 ms   |
| Replay  | 8          | 2.12 / 3.41 ms  | 16.89 / 20.52 ms   |

The six extra statements on a new key are: the cleanup, reading `lock_timeout`, setting it,
the claim, restoring it, and recording the result. At 2 ms RTT a key costs about 12 ms, six
round trips, which matches the model. Concurrency (16 workers, local):

| Workload                    | No key                   | Keyed                                                      |
| --------------------------- | ------------------------ | ---------------------------------------------------------- |
| 16 Users, one Chat each     | 2,567 ops/s, p99 10.9 ms | 1,920 ops/s, p99 14.6 ms                                   |
| 1 User, 16 Chats            | 496 ops/s, p99 157 ms    | 409 ops/s, p99 198 ms                                      |
| 8 copies of each keyed send | —                        | 72.7 groups/s, 71 statements per group (1 run + 7 replays) |

- The 1-User row is the documented per-User serialization on the Credit row (lock step 4). It
  is required for exact accounting and is independent of keys.
- With a 1M-record table, half of it expired, each keyed request drains a 100-record batch, so
  keyed p50 rises to 6.3 ms and replay p50 to 4.1 ms until the backlog clears. Steady state has
  no backlog.

**Assessment:** the overhead is real, but it buys correctness on operations that a User can
perform at most 10 or 100 times per Usage Window, each followed by seconds of inference. Saving
one statement with `SET LOCAL lock_timeout TO DEFAULT` would depend on nobody ever setting a
session-level `lock_timeout`. Pipelining (pgx batches) would give up sqlc's simple API.
Neither benefit justifies the complexity. **No change.** `TestOnlyTheKeyWaitIsBounded` shows
why the timeout must be restored after the claim.

### F11. Test quality

| Test                                                             | Problem                                                                                                                             | Action                            |
| ---------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| `TestPagingWhileWorkspacesBecomeActive`                          | Touched rows with handwritten `clock_timestamp()` SQL, the desired behavior, so it could not detect F4                              | Uses `TouchTx`                    |
| `TestAnExpiredKeyRunsTheRequestAgain`                            | The record was always removed by the request's own batch cleanup, so the reclaim branch (the F2 deadlock source) was never executed | Adds a 100-record backlog         |
| `TestHistoryChangesRacingAProjectWorkspaceDeletionNeverDeadlock` | Randomized stress; passes without the F2 interleaving, which it never constructs                                                    | Kept; F2 has a deterministic test |
| `TestOnlyTheKeyWaitIsBounded`, `TestARepeatGivesUp…`             | Real 3–4 s waits; unavoidable because the timeout is PostgreSQL's, and their bounds are generous                                    | Kept                              |

Also checked:

- **Upgrade tests:** `TestUpgradeFromTitleFinalizedAndTimestampOrder` covers 00004/00005.
  Migrations 00006–00008 are additive.
- **Cross-User tests:** they exist at both the domain and HTTP layers.
- **Leaks:** goleak runs where goroutines are started.
- **Shared test infrastructure:** the new tests use the shared `databasetest` database
  helpers.

### F12. Go readability and maintainability (STYLE PREFERENCE unless noted)

- **Structure.** The domain-oriented modular monolith is sound: nested `internal/` keeps
  generated queries private, cross-domain atomicity is explicit (`pgx.Tx` participants:
  `CreateTx`, `HoldTx`, `TouchTx`, `ChargeTx`), and there are no repository or service
  interfaces, factories or DI frameworks. I found no structural problem.
- **`changeHistory[T]`:** worth keeping. It centralizes the lock-order protocol (hold Workspace,
  lock Chat, change, new generation, touch last) for send, edit and retry. That is a
  correctness invariant, not deduplication.
- **`inTx[T]` + `once[T]`:** one layer too many. `once` has a single caller, and reading a Send
  means following `Send → changeHistory → inTx → once → claim → do(tx) → change(q, tx)`, five
  callback hops. Folding `once` into `inTx` would remove one generic function and one closure
  without losing anything. Optional, not done here.
- **Positional parameters:** `Send(ctx, u, chatID, content, idempotencyKey string)` and
  `Edit(…, chatID, messageID uuid.UUID, content, idempotencyKey string)` have adjacent
  same-typed parameters that compile when swapped. Tests would catch a swap. The Google style
  guide suggests an option struct when this becomes error-prone; it is not yet worth the
  churn.
- **Errors:** wrapping with `%w` and sentinel errors mapped by a table in `httpapi.failure` is
  idiomatic. Unknown errors are logged and answered with a bare 500, so query text never
  leaks.
- **Cancellation:** `pgx.BeginFunc` rolls back with the request context; on cancellation pgx
  closes the connection rather than reuse it in an unknown state, so no connection leaks.

## 4. PostgreSQL lock dependency graph

Row locks only; every statement also takes `ROW EXCLUSIVE`/`ACCESS SHARE` table locks, which
never conflict with each other. "KS" = `FOR KEY SHARE`, "NKU" = `FOR NO KEY UPDATE`, "U" =
`FOR UPDATE`/delete.

```text
Keyed request, before its transaction (autocommit, never waits):
  chat_requests rows (own expired key + oldest 100 expired)  U, SKIP LOCKED  → delete

Chat history change (send / edit / retry), one transaction:
  1 chat_requests (new row: invisible, chat_id NULL)  ── FK → users KS
      └ conflict with a committed row: U (lock only) → replay → COMMIT  (terminal, no further locks)
  2 project_workspaces[W]            KS     (HoldTx)
  3 chats[C]                         U      (LockOwnedChat)
  4 credit_usage[user]               U      (ChargeTx; first charge: insert + FK → users KS)
  5 messages[C,*]                    insert/update/delete (FK → chats[C] KS: already held)
      └ truncation cascades → attachments of deleted messages  U
    chats[C].pending_generation_id   (already held)
  6 project_workspaces[W]            NKU    (TouchTx)
  7 chat_requests (own new row)      update (FK → chats[C] KS: already held)

Start, one transaction:
  1 chat_requests (new row) ── FK → users KS
  4 credit_usage[user]  U
    insert project_workspaces[W'] (FK users KS), chats[C'] (FK W' KS), messages (FK C' KS) — all new rows
    chat_requests (own row) update (FK C' KS)

Rename / automatic title:  project_workspaces[W]  NKU   (single statement)

Workspace delete:
  project_workspaces[W] U ──cascade→ chats[C…] U ──cascade→ messages U ──→ attachments U
                                                └─cascade→ chat_requests where chat_id = C U

Future User delete (not offered):
  users[u] U ──cascade→ project_workspaces … (as above), credit_usage, attachments, chat_requests
```

Conflict analysis:

| Pair                                                             | Result                                                                                                                              |
| ---------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| History change vs Workspace delete                               | Both take W before C: no cycle (fixed before this audit; stress-tested)                                                             |
| History change holding a committed `chat_requests` row vs delete | **Cycle (F2)**; removed, since a transaction now never holds a committed record except as a terminal replay                         |
| Replay vs delete                                                 | Replay holds the record, takes nothing else: delete waits a few ms, no cycle                                                        |
| Pre-transaction cleanup vs anything                              | `SKIP LOCKED` everywhere: never waits, no cycle                                                                                     |
| Two changes in one Chat                                          | Serialize at step 3                                                                                                                 |
| Two Chats of one Workspace                                       | KS is compatible with KS and NKU; serialize at step 4 (same User) then step 6; acquisition order is the same                        |
| Credit charges across Workspaces                                 | One `credit_usage` row per User, always taken after the Chat and before the touch: no cycle                                         |
| Start vs history change                                          | Start takes only the Credit row and new rows: no cycle                                                                              |
| Rename vs history change                                         | Rename takes only W NKU; the change's KS is compatible; its step-6 NKU waits for the rename: no cycle                               |
| Rename vs delete                                                 | Single row: no cycle                                                                                                                |
| `SetChatRequestResult` FK check                                  | KS on a Chat this transaction already holds U: no new wait (**disproven** concern)                                                  |
| User delete vs first charge                                      | **Cycle**, already documented: users U → cascade to chats vs charge's FK KS on users. Account deletion must delete Workspaces first |
| GO-08 persistence                                                | Must follow 2 → 3 → 4 → 6 (§F8); Chat → Workspace order deadlocks with delete                                                       |
| GO-09 Attachment linking                                         | Must link inside a history change after step 3; the orphan sweep touches only unlinked rows                                         |

**Bounded retries:** not added. With no remaining cycles, and only READ COMMITTED (no
serialization failures), a retry loop would only mask a future inversion. The client already
has a safe retry: Idempotency-Keys make a repeat of an ambiguous failure harmless.

## 5. Changes made

Production:

- `internal/database/queries/project/project.sql`: `TouchProjectWorkspace` and
  `RenameProjectWorkspace` set `updated_at = greatest(updated_at, clock_timestamp())` (F4).
- `internal/database/queries/chat/request.sql`: `DeleteExpiredChatRequests` also deletes the
  request's own expired record (`SKIP LOCKED`); `ClaimChatRequest` never updates a committed
  record (F2).
- `internal/database/queries/chat/message.sql`: `ListOwnedChatHistory` replaces
  `ListMessages` + `ListMessageAttachments` (F5).
- `internal/chat`: `Messages` uses the single statement; `validateContent` rejects NUL and
  invalid UTF-8 (`ErrInvalidText`); `inTx` passes the key to the cleanup.
- `internal/project`: `truncateName` used by `DefaultName` and `SetGeneratedName`; `Rename`
  rejects NUL and invalid UTF-8 (`ErrNameInvalid`); generated titles are cleaned (F3, F7).
- `internal/httpapi`: 400 mappings for the two new errors; 409 declared on the four
  Credit-spending routes; rename summary corrected and 409 removed (F6).
- Regenerated: sqlc packages, `apps/api/openapi.json`, `packages/api-client/src/generated-go`.
- Docs: `apps/api/ARCHITECTURE.md` (lock-step-1 rule, sidebar monotonicity), ADR 0008
  (retention semantics, edited content, delayed start).

Tests and tooling:

- `databasetest.WaitUntilBlockedBy` for deterministic interleavings.
- New tests: §3 F2–F7 and `TestARepeatOfARequestStillRunningIsAConflict`,
  `TestTextWithANulCharacterIsABadRequest` (HTTP).
- `declaredStatusesOnly` contract check on the black-box test server.
- `internal/chat/request_bench_test.go`: benchmarks with a statement counter, a delaying TCP
  proxy, and latency percentiles.

## 6. Benchmark methodology

```sh
cd apps/api
export TEST_DATABASE_URL="postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable"
go test ./internal/chat -run '^$' -bench 'RoundTrip|Send$|Messages' -benchtime 2000x
LAMBDA_BENCH_RTT=1ms go test ./internal/chat -run '^$' -bench 'RoundTrip|Send$|Messages' -benchtime 500x
go test ./internal/chat -run '^$' -bench 'Concurrent|Contention' -benchtime 4000x
LAMBDA_BENCH_REQUESTS=1000000 go test ./internal/chat -run '^$' -bench 'Send$' -benchtime 2000x
LAMBDA_BENCH_MAX_CONNS=4 go test ./internal/chat -run '^$' -bench SendBurst -benchtime 1000x
```

- Hardware: i7-13700F (24 threads), Windows 11, PostgreSQL 17 in Docker Desktop on the same
  machine. Each benchmark gets a fresh migrated database.
- Credits are made unlimited for benchmarking by dropping the `credits_used >= 0` check in the
  throwaway database and starting each User at −10⁹. The charge statement is unchanged.
- `LAMBDA_BENCH_RTT=1ms` requests 0.5 ms per direction, but Windows sleep granularity made the
  **measured** `SELECT 1` round trip 2.04 ms p50. Results are labelled "2 ms RTT" for that
  reason.
- Windows' timer resolution quantizes sub-millisecond percentiles (a p50 of "0" means under
  about 0.5 ms). Means (`ns/op`) are exact.
- **Not measured:** database CPU (no `pg_stat_statements` in the container), lock-wait
  duration per statement, and allocations (no material allocation work in these paths). Treat
  absolute numbers as this machine's. Statement counts and relative differences are the
  portable results.

Query plans (`EXPLAIN (ANALYZE, BUFFERS)`) used a scratch database seeded as follows (2,000
Users, 100,000 Workspaces, 1,002,000 Messages, one Chat with 2,010 Messages and 503
Attachments):

```sql
INSERT INTO users (workos_user_id) SELECT 'user_' || g FROM generate_series(1, 2000) g;
INSERT INTO project_workspaces (user_id, name, updated_at)
SELECT u.id, 'w' || g, now() - g * interval '1 minute' FROM users u, generate_series(1, 50) g;
INSERT INTO chats (project_workspace_id) SELECT id FROM project_workspaces;
INSERT INTO messages (chat_id, position, role, type, content)
SELECT c.id, g, CASE WHEN g % 2 = 1 THEN 'user' ELSE 'assistant' END::message_role, 'result', repeat('x', 400)
FROM chats c, generate_series(1, 10) g;
-- plus 2,000 more Messages and 503 ready Attachments in one Chat; VACUUM ANALYZE.
```

| Query                                   | Plan                                                                                          | Time    |
| --------------------------------------- | --------------------------------------------------------------------------------------------- | ------- |
| `ListOwnedChatHistory` (2,010 Messages) | PK + `(user_id, updated_at, id)` index; bitmap on `(chat_id, position)`                       | 1.92 ms |
| `ListProjectWorkspaces` (page of 50)    | `(user_id, updated_at, id)` index; per-row index on `chats(project_workspace_id, created_at)` | 0.48 ms |
| `AppendMessage`                         | backward index-only scan for `max(position)`                                                  | 0.13 ms |
| `DeleteExpiredChatRequests` (1M rows)   | PK + `created_at` index scans, 100 deleted                                                    | 0.77 ms |

**Scalability notes:**

- History is returned unbounded. 2,010 Messages of 2 KB is about 4 MB of JSON; that is fine
  today, but GO-08's context management should bound what it reads. Add pagination only when
  the product needs it.
- Per-User serialization at the Credit row is inherent (F10). The idempotency table is bounded
  (F9). The pool is the real limit (F1). No caching, extra services or other languages are
  warranted by these measurements.

## 7. Validation results

| Command                                                                | Result         |
| ---------------------------------------------------------------------- | -------------- |
| `npm run format` / `npm run format:check` (root)                       | pass           |
| `npm run lint` (root, includes golangci-lint)                          | pass, 0 issues |
| `npm run typecheck` (root: api, api-legacy, web, api-client, loadtest) | pass           |
| `npm run check:db --workspace @lambda/api` (sqlc diff)                 | pass           |
| `npm run test:api-client`                                              | pass           |
| `go test -count=1 ./...` (Windows, PostgreSQL 17)                      | pass           |
| `go test -race -count=1 ./...` (`golang:1.27` container)               | pass           |
| New interleaving tests `-count=25`                                     | pass, 25/25    |

Every new reproduction test failed on the unchanged code, with the outputs quoted in §3. The
contract check was shown to fail when the 409 declarations were removed.

## 8. Remediation plan

1. **Before production:** set `pool_max_conns` per deployment (F1). Restore the stripped comment
   on `ClaimChatRequest`'s `WHERE false` and on `DeleteExpiredChatRequests` (see §9).
2. **In GO-08:** claim/lease on the Chat row; persistence in lock order 2→3→4→6; `generationId`
   in responses and completion input; clean provider output; refund policy as one statement
   with the generation clear (F8).
3. **Optional:** fold `once` into `inTx` (F12); a golden test for stored result JSON (F9);
   `CHECK (char_length(name) <= 100)` after GO-10 (F7); bound history-change lock waits if F1
   recurs with GO-08 (F1 option c).

## 9. Remaining uncertainties

- **External edits during the audit:** while this audit ran, a process outside this session
  rewrote files across the working tree. It removed comments, including package doc comments
  in `internal/auth`, `internal/config`, `api-legacy`, `.github/workflows`, and this audit's
  SQL comments in `request.sql` and `project.sql`, and reflowed Go struct literals. I did not
  revert those edits. The code changes listed in §5 are intact and pass every check above, but
  review whether the comment removal was intended. `ClaimChatRequest`'s `WHERE false` in
  particular needs its explanation (F2).
- **Concurrency is not proven:** passing deterministic tests show the analysed interleavings
  behave correctly. They do not prove there are no others; the lock graph in §4 is the
  argument for those.
- **Production latency and database CPU** were not measured; production RTT and pool size will
  change the absolute numbers.
- **GO-08 behavior** is analysed, not tested, because it does not exist yet.

## 10. References

The load-bearing PostgreSQL behaviors (conflict-row locking, `now()` vs `clock_timestamp()`,
READ COMMITTED re-evaluation, NUL rejection, deadlock detection) were verified empirically in
this repository; the links are for further reading.

- PostgreSQL 17: [Current date/time functions](https://www.postgresql.org/docs/17/functions-datetime.html#FUNCTIONS-DATETIME-CURRENT),
  [Read Committed isolation](https://www.postgresql.org/docs/17/transaction-iso.html#XACT-READ-COMMITTED),
  [Row-level locks and deadlocks](https://www.postgresql.org/docs/17/explicit-locking.html),
  [`INSERT … ON CONFLICT`](https://www.postgresql.org/docs/17/sql-insert.html#SQL-ON-CONFLICT),
  [`FOR UPDATE … SKIP LOCKED`](https://www.postgresql.org/docs/17/sql-select.html#SQL-FOR-UPDATE-SHARE),
  [`lock_timeout`](https://www.postgresql.org/docs/17/runtime-config-client.html#GUC-LOCK-TIMEOUT),
  [`pg_blocking_pids`](https://www.postgresql.org/docs/17/functions-info.html),
  [Character types](https://www.postgresql.org/docs/17/datatype-character.html).
- pgx: [`pgxpool.ParseConfig`](https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool#ParseConfig),
  [`QueryTracer`](https://pkg.go.dev/github.com/jackc/pgx/v5#QueryTracer),
  [`BeginTxFunc`](https://pkg.go.dev/github.com/jackc/pgx/v5#BeginTxFunc).
- [sqlc documentation](https://docs.sqlc.dev/); [huma: errors and responses](https://huma.rocks/features/response-errors/).
- Idempotency: [IETF draft-ietf-httpapi-idempotency-key-header](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/),
  [Stripe idempotent requests](https://docs.stripe.com/api/idempotent_requests),
  [AWS Builders' Library: Making retries safe with idempotent APIs](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-APIs/).
- Leases and fencing: [Kubernetes Leases](https://kubernetes.io/docs/concepts/architecture/leases/),
  [Kleppmann, "How to do distributed locking"](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html),
  [Temporal: detecting Activity failures](https://docs.temporal.io/encyclopedia/detecting-activity-failures).
- Go style: [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments),
  [Google Go Style Guide](https://google.github.io/styleguide/go/),
  [Uber Go Style Guide](https://github.com/uber-go/guide/blob/master/style.md).
