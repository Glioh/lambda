# Lambda

Lambda is an AI workspace application.

A user owns Project Workspaces. Each Project Workspace contains one or more Chats.
Chats contain Messages and may branch into other Chats.

## Canonical language

### Project Workspace

A user-owned workspace containing Chats and project-level artifacts.

Use: `Project Workspace`
Avoid using `Project` when referring to the product/domain concept in prose. In code,
`project` is the accepted short name: the Go package `project`, `/api/projects` routes,
and generated identifiers. The database table is `project_workspaces`.

### Chat

A user-visible discussion owned by exactly one Project Workspace.

A Chat owns:

- Messages
- Attachments associated with those Messages
- Chat history
- Context checkpoints and summaries
- Chat-specific execution/results

Use: `Chat`
Avoid: `Conversation`, `thread`

### Message

A user or assistant turn belonging to exactly one Chat.

Messages must not be shared implicitly between Chats.

### Attachment

An image a User includes with a Message. An Attachment belongs to exactly one Message
once that Message is sent.

Use: `Attachment`
Avoid: `upload`, `file` (as the domain term)

### Branch

A Chat created from another Chat at a Branch Point.

A Branch evolves independently from its parent after the branch point and may
itself have child Branches.

### Branch Point

The Message in the parent Chat where a Branch begins.

### User

A person with a Lambda identity who owns Project Workspaces. The User is Lambda's own
identity, distinct from the account held by the authentication provider.

Use: `User`
Avoid: `account`, `customer`, `member`

### Plan

The entitlement level a User holds: Free or Pro. A Plan determines the User's Credit
Allowance.

Use: `Plan`
Avoid: `tier`, `subscription` (a subscription is a billing arrangement, not the Plan)

### Credit

The unit a User spends to receive one AI response.

Use: `Credit`
Avoid: `point`, `usage point`

### Credit Allowance

The number of Credits a Plan grants per Usage Window.

Use: `Credit Allowance`
Avoid: `quota`, `limit` (as the domain term)

### Usage Window

The period over which a Credit Allowance applies. It starts when the User spends their
first Credit, not on a calendar boundary.

Use: `Usage Window`
Avoid: `billing period`, `month`

## Domain model

```text
User
└── Project Workspace
    └── Chat
        ├── Messages
        │   └── Attachments
        └── Context checkpoints
```

Creating a Project Workspace creates its first Chat. Today every Project Workspace has
exactly one Chat; additional Chats and Branches are later features. Ownership,
isolation, and deletion rules live in ADR 0001.

## Architecture

`apps/web` (Next.js) calls `apps/api` (Go) over HTTP/SSE. The API is a domain-oriented
modular monolith: `httpapi` owns transport; domain packages (`user`, `project`, `chat`,
`attachment`, `usage`) own behavior and their private sqlc queries; `ai`, `storage`, and
`auth` own external providers. `apps/api/ARCHITECTURE.md` is the placement guide. The
backend runs entirely in Go. Web and API build and deploy independently. The web has
no direct database access; the Go API owns PostgreSQL migrations and provider credentials.
See the ADRs in `docs/adr/`, which win over this file.
