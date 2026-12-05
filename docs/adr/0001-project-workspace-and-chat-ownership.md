# ADR 0001: Project Workspace and Chat Ownership

- Status: Accepted
- Date: 2026-08-12 (condensed 2026-12-05)

## Decision

A Project Workspace exclusively owns its Chats and project-level artifacts. A Chat
belongs to exactly one Project Workspace for its whole life and exclusively owns its
Messages, Attachments, and context checkpoints/summaries. Chats are isolated: one Chat
never reads another Chat's Messages or context, so Chat-scoped queries always filter by
Chat identity. "Chat" is the canonical term; "conversation" and "thread" are not used.

Deleting a Chat deletes everything it owns; deleting a Project Workspace deletes its
Chats and everything they own. Database-owned deletes are atomic. Cleanup of external
storage or provider state runs after the database transaction and must be idempotent
and retryable.

Services own transaction boundaries. These use cases are atomic: creating a Project
Workspace with its first Chat, Message, and Attachments; edit or retry invalidating
later Messages; deleting a Chat or Project Workspace. AI calls, streaming, and external
cleanup never run inside a database transaction.

## Consequences

- Billing, security, or audit records may outlive deleted workspace content when
  retention requires it, but must not keep live content.
- Changing Chat ownership, isolation, or the owned-child lifecycle requires a new ADR.
