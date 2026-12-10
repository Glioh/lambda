# ADR 0018: Secrets Manager for Per-User Credentials (AH7.6)

- Status: Accepted for internal implementation by the repository owner (issue #123, 2026-12-10); no connector is enabled in production by this decision
- Date: 2026-12-10
- Related: [#123](https://github.com/Glioh/lambda/issues/123), parent [#82](https://github.com/Glioh/lambda/issues/82), ADRs [0011](0011-agent-tool-capabilities-and-threat-controls.md), [0015](0015-e2b-sandbox-boundary.md)

## Context

ADR 0011 requires reusable connector credentials to stay in trusted services, brokered at
dispatch, narrow, revocable and redacted. Until now the only connector credential was an
operator token file read by the GitHub MCP live smoke test. Durable runs (AH7) will need to
resolve a credential inside an activity without placing it in workflow history.

## Decision

Add a `secrets` owner in the Go API with envelope encryption under a versioned key ring from
trusted configuration:

- **Keys.** `SECRETS_KEK_RING` lists `id:base64(32 bytes)` entries; `SECRETS_ACTIVE_KEK` names
  the KEK used for new wraps. Other entries are retired: they only unwrap. Without a ring the
  service is disabled and its routes return 503.
- **Envelope.** Per write, a fresh random 256-bit DEK seals the value with AES-256-GCM; the
  active KEK seals the DEK with AES-256-GCM. AAD binds a domain label, User ID, secret ID,
  purpose and version (plus KEK ID for the DEK wrap), so swapping rows, Users, purposes,
  versions or KEK IDs fails authentication. The stored form is one versioned binary encoding
  with a strict, fuzzed decoder.
- **Identity.** One secret per User and purpose. The purpose set is closed (`github_mcp`).
  Replacing increments the version and draws a new DEK; revoke keeps metadata and denies
  resolution until the next replace; delete removes the row.
- **Owner API.** Create/replace, list metadata, revoke, delete. No read-back over HTTP.
- **Resolution.** Trusted `Resolve(grant)` only. The grant comes from persisted run state and
  the connector descriptor, never from model, tool-argument or sandbox input. Resolution
  requires a `running` run owned by the grant's User and records a content-free audit row in
  the same transaction before the value is released. The returned `Value` redacts itself in
  every string, format, JSON, text, slog and gob encoding and cannot be decoded from JSON, so
  it cannot be serialized into logs, HTTP responses, stored rows or Temporal payloads.
- **Rotation.** Re-wrap DEKs under the active KEK with conditional writes; ciphertext is
  unchanged and reads succeed throughout. Remove a retired KEK only after rotation reports
  zero remaining envelopes under it.
- **Audit.** Content-free rows (action, outcome, version, KEK ID, optional run) that survive
  secret deletion and are removed with the User.

## Consequences

- The GitHub MCP connector resolves its token per call for the run's owning User and passes
  it only to the pinned child process environment. Production still does not register the
  connector; enabling it remains gated by ADR 0011.
- A compromised API process with the ring can decrypt everything; the ring is the root of
  trust. Moving the KEK into a cloud KMS is a later adapter when a deployment selects one.
- Go strings cannot be reliably zeroed; `Value` keeps bytes and zeroes them on `Destroy`, but
  copies made for a child process environment are outside that control.
