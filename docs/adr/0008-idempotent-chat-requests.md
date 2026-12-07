# ADR 0008: Credit-Spending Chat Requests Accept an Idempotency-Key

- Status: Accepted
- Date: 2026-12-07

## Decision

Starting a Chat, sending a Message, edit-and-resend and retry each spend a Credit and change
Chat history. Each accepts an optional `Idempotency-Key` request header, following the IETF
HTTPAPI draft "The Idempotency-Key HTTP Header Field". The client generates a new key (a
UUID) for each User action and sends the same key only when it repeats that action because
the response was lost.

The API records `(User, key)` in `chat_requests` inside the same transaction that spends the
Credit and changes the history, with a fingerprint of the request and the operation's result:

- A repeat after the first committed returns the stored result with the original status,
  spending nothing and changing nothing.
- A repeat while the first is still running waits on the table's primary key, at most 3
  seconds, until the first commits (then replays) or rolls back (then runs itself). After 3
  seconds it gets 409 with problem type `urn:lambda:problem:request-in-progress`. The limit
  applies only to that wait; the rest of the request waits for locks as any other does.
- A failed request (no Credits, invalid input, Chat not found) records nothing, so retrying
  it with the same key runs it again.
- A key reused for a different request gets 422 with problem type
  `urn:lambda:problem:idempotency-key-reused`. The fingerprint is SHA-256 over the
  operation and every argument that changes its outcome: the Chat and Message IDs from the
  path and the content exactly as sent. The User is not hashed because keys are per User.
- A key is 1 to 255 visible ASCII characters (`!` to `~`), the draft's string form without
  spaces. Anything else is rejected before anything runs: 422 from HTTP validation, or
  `chat.ErrInvalidRequestKey` for other callers.
- Without a key a request always runs. An intentional second retry is a new action and gets
  a new key.

### Retention and deletion

- A record can be replayed for at least 24 hours: that is a minimum, not an exact expiry.
  Expiry is best-effort cleanup, not a promise to run again: a record that expires while its
  repeat is already running is still replayed.
- Before its transaction, every keyed request deletes its own key's record if it has expired,
  then up to 100 other expired records, oldest first, whoever they belong to (all
  `FOR UPDATE SKIP LOCKED`, indexed by the primary key and `created_at`). A keyed request adds
  at most one record, so this keeps the table bounded, including records of Users who never
  return, without a background job. An expired record is deleted, never taken over in place
  inside the transaction: it names a Chat, and holding it there deadlocked with that Chat's
  Project Workspace delete (`docs/research/go-backend-correctness-audit.md`).
- A record keeps the full result, which can include Message content, until it expires or its
  Chat is deleted. An edit or retry that later deletes or changes those Messages does not
  remove that copy, and a repeat inside the window replays it, as the draft requires.
- Deleting a Project Workspace deletes the record of the start that created it, so a delayed
  repeat of that start, arriving after the delete, starts a new Chat and spends a Credit.
  Keeping a tombstone to prevent that would keep a record of deleted content's existence; the
  client cannot plausibly delete a Workspace whose creating response it never received.
- A record references the Chat its result describes, `ON DELETE CASCADE`. Deleting the Chat or
  its Project Workspace deletes the stored results, which contain Message content, so no copy
  outlives the deletion (ADR 0001). A repeat after that runs again and gets 404. Deleting the
  User deletes their records.

### Deviation from the draft

The draft recommends answering a concurrent duplicate with 409 at once. Lambda waits up to 3
seconds instead and then replays. A duplicate typically arrives while the first request is
committing, a few milliseconds from done, and a client given 409 would only retry. Waiting
gives it the real result in one round trip, and the 3-second limit, after which Lambda does
answer 409, keeps a stuck first request from tying up its duplicates. Everything else follows
the draft: the header name, replaying the first response, and 422 for a key reused with a
different request.

## Why

Charging a Credit atomically with the history change prevents paying for nothing, but not
paying twice: if the connection drops after the commit, the client cannot tell whether the
request ran, and repeating it stored a second Message and spent a second Credit. PostgreSQL
already holds the state and the locks the operation needs, so the record lives there and
works across API replicas.

## Considered Options

- **Redis or a distributed lock.** Another system to run, and the record would not commit
  atomically with the Credit and the history.
- **A generic idempotency middleware storing HTTP responses.** It cannot share the
  operation's transaction, and storing transport output in the domain is the wrong owner.
- **Client-chosen Message IDs as the dedupe key.** Covers sends, but not starts, edits or
  retries, which do not create a Message the client can name.
- **Require the header.** Keeps every client honest, but breaks the OpenAPI client until
  GO-10 and adds nothing for tools that never retry.
- **A per-User cleanup on that User's next request.** Never cleans up after inactive Users.
- **Storing only IDs and re-reading on replay.** A replay would no longer return the first
  response once the data changed, which the draft requires.

## Consequences

- The web app (GO-10) sends `Idempotency-Key: crypto.randomUUID()` with each start, send,
  edit and retry, reuses it when it retries that same request after a network error, and
  treats 409 `request-in-progress` as "retry the same request shortly".
- A replayed start returns the Project Workspace as it was created, even if it has since been
  renamed.
- Results are stored as JSON of the domain value, so changing those types needs care while
  keys from before the change can still be replayed (24 hours).
