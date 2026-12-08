# GO-05 through GO-09 acceptance

Verified locally on 2026-12-08 against PostgreSQL, WorkOS, OpenAI and R2. This
record supplements the permanent regression tests; private browser screenshots,
credentials and signed object URLs are intentionally excluded.

| Issue       | Evidence                                                                                                                                                                                                                              |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| GO-05 (#80) | Real hosted sign-in and sign-out; authenticated Go reads; 45 missing/invalid-token resource requests rejected with 401; JWT and User synchronization regression suites.                                                               |
| GO-07 (#81) | Ordered streaming, cancellation, timeouts, configurable OpenAI adapter and mock-provider tests; real text and vision responses through Go.                                                                                            |
| GO-08 (#71) | Browser start/send/edit/retry/reload/stop; manual rename preserved during generation; duplicate completion returns 409 without a paid resubmission; partial answers survive reload; permanent lifecycle and PostgreSQL failure tests. |
| GO-09 (#61) | Real direct R2 upload, finalization, image rendering, owner reads, vision inference and deletion; live R2/CORS adapter checks; PostgreSQL ownership, validation, limits and sweep tests.                                              |

## Execution guarantees

- Paid history changes spend one Credit atomically and assign a generation ID.
  Concurrent duplicate completion claims permit only one execution. Last-Credit
  contention permits only one paid inference; provider histories remain Chat scoped.
- Checkpoints are derived from history. Edits and retries invalidate affected
  checkpoints within their history transaction; unaffected checkpoints remain reusable.
  Repeated compaction, boundary mutations and cancellation have regression tests.
- Titles run concurrently, remain bounded to ten seconds and finish before `[DONE]`.
  Failures are nonfatal and conditional writes preserve manual renames.
- Persistence has its own five-second budget, whole-transaction transient retries,
  capped exponential backoff and jitter. Generation receipts reconcile ambiguous
  commits. Deletion and supersession cannot resurrect stale answers or checkpoints.
- A persistence error precedes `[DONE]`; transport termination does not imply a saved
  answer. The UI preserves unconfirmed text for copying. Inference is never retried
  automatically, and failures, cancellation and timeouts do not refund Credits.
- Image retrieval and compaction have stage limits within the shared generation
  deadline; provider inactivity is bounded. Retrieval failure cannot silently omit
  requested images. Partial answers retain an explicit incomplete status.

Browser fault injection verified unconfirmed-answer copying and conflict handling;
it did not simulate a real database outage. Separate integration tests inject
PostgreSQL persistence failures, including lost commit acknowledgements. Concurrency
tests use channels/barriers rather than sleeps.

The browser session consumed seven Credits through explicit paid actions and deleted
its two test Workspaces and test Attachment. Pre-existing Chats were preserved.
The replacement characters found in incomplete-answer and loading-image labels were
corrected after the browser run. The embedded compaction prompt is tracked as UTF-8.

## Remaining scope

GO-10 (#76) and the migration parent (#63) remain open. Legacy backend, Prisma and
benchmark-only completion code still require final cleanup, Go benchmark comparison
and cutover documentation. No queue, durable result store or Rust runtime was added.
Crash recovery after a consumed completion claim still requires an explicit paid retry.

Session refresh was not forced through token expiration. Live CORS checks covered the
configured allowed origin, without an explicit forbidden-origin probe. One initial
vision response declined the task; an edited prompt returned the correct colors with
the same Attachment. Local browser evidence remains under `dogfood-output/`.
