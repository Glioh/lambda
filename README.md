# Lambda

Lambda uses npm workspaces for its independently runnable web and API applications.

## Getting Started

Use Node.js 24 LTS and Go 1.27.4, install dependencies, then start the web app with
the Go API:

```bash
npm install
npm run dev
```

Web runs at [http://localhost:3000](http://localhost:3000). API runs at
[http://localhost:4000](http://localhost:4000), with health available at
`GET /api/health`.

Run either application independently with `npm run dev:web` or `npm run dev:api`.

## Local container stack

From the repository root, run `docker compose up --build --wait` with Docker Compose v2 or
newer. Open http://localhost:3000 and check http://localhost:4000/api/health. Use
`docker compose ps -a` to check the stack. The migration task should exit successfully.
Use `docker compose logs api worker` to inspect the services and `docker compose down`
to stop them. PostgreSQL data persists in a local volume. The Temporal development server
loses workflow history when stopped.

Compose publishes only the web and API ports on loopback. It uses a separate PostgreSQL
database, a local mock model and placeholder WorkOS settings. Expect a WorkOS key lookup
warning and 401 responses on protected routes with the placeholders. To exercise sign-in,
set all three local overrides in your shell or ignored root `.env` before starting:

- `LAMBDA_LOCAL_WORKOS_CLIENT_ID` and `LAMBDA_LOCAL_WORKOS_API_KEY` for a development client
  with `http://localhost:3000/callback` registered
- `LAMBDA_LOCAL_COOKIE_PASSWORD` with a fresh random secret of at least 32 characters

Without an override, Compose generates a new cookie secret on each web start. The stack keeps the
engineering allowlist empty and leaves R2, E2B and paid model access unconfigured.
Real sign-in contacts WorkOS. No AWS credentials are required.

Run `node --test test/containers.e2e.mts` against the running stack to smoke-test the
standalone web app, static assets, API proxy, database migration and streamed mock response.

Both Dockerfiles use the repository root as build context. Build individual release
images with `docker build -f apps/web/Dockerfile -t lambda-web .` and
`docker build -f apps/api/Dockerfile --target api -t lambda-api .`. Substitute
`worker` or `migrate` for the Go target and image suffix. The extra `mockllm` target
is local only. Supply secrets at runtime. The web image runs the standalone Next.js
server and reads `API_URL` from its environment.


This project uses [`next/font`](https://nextjs.org/docs/app/building-your-application/optimizing/fonts) to automatically optimize and load [Geist](https://vercel.com/font), a new font family for Vercel.

## API structure

The web uses the Go API in `apps/api` for Project Workspaces, Chats, completion streams,
Credits and attachment capabilities. The Next.js proxy forwards authenticated resource
requests using a server-held WorkOS access token. Chat history and completions use canonical
Chat UUIDs; Project Workspace IDs remain navigation and naming identifiers.


Install Go 1.27.4 alongside Node.js 24. `npm run dev:api` uses the pinned Air version
for live reload and loads the root `.env`. `npm run start --workspace @lambda/api`
runs Go without reload using the process environment. `API_HOST` / `API_PORT` override
`HOST` / `PORT` (defaults: `localhost:4000`); `LOG_LEVEL` defaults to `info`. `DATABASE_URL`,
`WORKOS_CLIENT_ID` (the AuthKit client ID whose tokens are accepted), and `WORKOS_API_KEY`
(for the `external_id` sync) are required; apply migrations first with
`npm run db:migrate --workspace @lambda/api`.

`apps/api/ARCHITECTURE.md` is the canonical guide to package ownership, dependency
direction, and where new backend code goes. In short:

| Location in `apps/api` | Responsibility |
| --- | --- |
| `cmd/api/` | Composition root: configuration, logging, signals, wiring, startup and shutdown |
| `cmd/openapi/` | Export the registered Huma API without starting a server |
| `cmd/migrate/` | Apply the goose migrations to `DATABASE_URL` |
| `cmd/mockllm/` | OpenAI-compatible mock LLM for benchmarks (`MOCK_*` settings) |
| `internal/httpapi/` | HTTP transport: routes, Huma operations, errors, SSE, graceful shutdown |
| `internal/<domain>/` | Product behaviour per domain (`user`, `project`, `chat`, `attachment`, `usage`) |
| `internal/<domain>/internal/<domain>db/` | sqlc-generated queries, private to the domain (do not edit) |
| `internal/auth/` | Authenticated principal; `auth/workos/` verifies AuthKit tokens and calls WorkOS |
| `internal/ai/` | Streaming model interface; `ai/openai/` adapter, `ai/mockllm/` mock for tests and benchmarks |
| `internal/database/` | Pool setup, migration runner, handwritten SQL in `queries/<domain>/` |
| `internal/config/` | Environment configuration and validation |
| `migrations/` | The single goose migration history |
| `test/` | Black-box HTTP tests |

Go tests sit beside their code as `*_test.go`. TypeScript tests stay in each
workspace's `test/`. See `CONTEXT.md` and `docs/adr/` for domain and decisions.

### Database

Development uses a local PostgreSQL 17 in Docker; there is no hosted database.
`npm run db:up --workspace @lambda/api` starts it on port 55433 with a persistent volume.

The schema is one set of goose migrations in `apps/api/migrations`. After changing a
migration or a query, run `npm run generate:db --workspace @lambda/api` to regenerate the
domain query packages; CI runs `check:db` to reject drift.

Only the Go API accesses PostgreSQL. The web has no database client or database credentials.
Use goose migrations; apply them with `npm run db:migrate --workspace @lambda/api`.
Legacy databases are no longer used and are not deleted by this cutover.

### Generated API client

`npm run generate:api` exports Go's code-first Huma OpenAPI, validates it with Redocly,
and generates Kubb output in `packages/api-client/src/generated`. The package exports
Go resource calls, query options, types, a generic client and the completion stream reader.
`npm run check:api-generated` checks generation and client compatibility;
CI rejects uncommitted generated output.

### Checks

Run `npm run format`, `npm run format:check`, `npm run lint`, `npm run typecheck`, and
`npm test` from the root. These cover TypeScript and Go: Prettier/gofmt,
ESLint/golangci-lint, TypeScript/go vet/go build, and both test suites. Air and
golangci-lint run via pinned `go run` commands; no global installation is needed.
CI installs Go and provides PostgreSQL for backend tests. See `loadtest/README.md` for disposable-database HTTP benchmarks.

## Learn More

To learn more about Next.js, take a look at the following resources:

- [Next.js Documentation](https://nextjs.org/docs) - learn about Next.js features and API.
- [Learn Next.js](https://nextjs.org/learn) - an interactive Next.js tutorial.

You can check out [the Next.js GitHub repository](https://github.com/vercel/next.js) - your feedback and contributions are welcome!

## Deploy on Vercel

The easiest way to deploy your Next.js app is to use the [Vercel Platform](https://vercel.com/new?utm_medium=default-template&filter=next.js&utm_source=create-next-app&utm_campaign=create-next-app-readme) from the creators of Next.js.

Check out our [Next.js deployment documentation](https://nextjs.org/docs/app/building-your-application/deploying) for more details.

### Go completion configuration

`OPENAI_API_KEY`, `OPENAI_BASE_URL` (default `https://api.openai.com/v1`),
`CHAT_MODEL` (default `gpt-4o-mini`) and `TITLE_MODEL` configure inference.
`CHAT_TIMEOUT_MS` defaults to 45000 and `CHAT_VISION_TIMEOUT_MS` to 90000;
each accepts 1–600000 milliseconds. Apply migration 00009 before serving completions.
The Go completion endpoint requires a paid pending generation from start/send/edit/retry.
The web streams from this Chat-scoped Go endpoint.

### Internal agent engineering API

Set `AGENT_ENGINEERING_USERS` to a comma-separated allowlist of WorkOS user IDs to enable
the authenticated deterministic mock agent endpoints for those users. An empty value keeps
agent routes disabled. The endpoints use only the fixed in-process mock model and tools.

### R2 Attachments (Go API)

Put `R2_ACCOUNT_ID`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY` and `R2_BUCKET_NAME`
in `apps/api/.env`. The Go start command and dev watcher load it alongside the root
`.env`. Apply migration 00010 before serving Attachments. Partial settings fail startup;
without R2 settings, Attachment routes return 503. Keep the bucket private.

`R2_ALLOWED_ORIGINS` is a comma-separated list of exact frontend origins, defaulting to
`http://localhost:3000`. Wildcards and URL paths are rejected. Apply the matching bucket
CORS policy in Cloudflare: methods PUT, GET and HEAD; allowed headers Content-Type,
Content-Length and Cache-Control; expose ETag. `npm run storage:cors --workspace @lambda/api`
can apply it when credentials permit bucket settings. Changing the environment variable
does not change the bucket policy automatically.

Upload flow: POST `/api/attachments` with `{mimeType, byteSize}`, PUT image bytes to
the returned R2 URL, then POST `/api/attachments/{id}/complete`. Send the signed headers;
browsers supply Host and Content-Length automatically. Start/send requests accept ready
`attachmentIds`, including with empty text. GET `/api/attachments/{id}` returns an
owner-only signed read URL; DELETE discards an unused Attachment.

Limits: PNG/JPEG/WebP, 4 MiB per upload, four images and 3 MiB combined per Message,
8192 pixels per edge and 16 million decoded pixels. Issuance allows 30 URLs per hour
and 20 pending Attachments per User. Model requests inline at most four recent images;
older images become text markers. The web uploads directly to R2 and finalizes through Go.

The hourly sweep expires unattached metadata and orphan objects after a 24-hour grace
period. Database deletions commit before best-effort object cleanup. Failed object deletes
are retried by the sweep; replace it with retryable jobs when a queue is introduced.

For live storage verification, set `RUN_R2_TESTS=1` and run
`npm run test:r2 --workspace @lambda/api` (PowerShell: `$env:RUN_R2_TESTS='1'`).
Ordinary tests use an in-memory object store and need no R2 credentials.

## Independent deployment

Build the web with `npm run build --workspace @lambda/web` and run it with
`npm run start --workspace @lambda/web`. Set `API_URL` to the Go service origin at
runtime so Next.js rewrites and server reads use the same API. Set the
WorkOS AuthKit client, API key, cookie password and callback URL in the web environment.
The callback is `/callback`; allow the deployed callback in WorkOS.

Build Go from `apps/api` with `go build -o api ./cmd/api` and run that binary with
its own database, WorkOS, OpenAI and R2 environment variables. Apply migrations before
starting it. Put an HTTP reverse proxy in front that flushes SSE, disables buffering
for completion responses and permits the configured generation deadlines plus persistence.
Go drains requests on SIGTERM with a ten-second shutdown deadline. The web proxy supplies
Bearer tokens; the API independently verifies every protected request.

API JSON logs use snake_case keys: `request_id`, `user_id`, `project_id`, `chat_id`,
`model`, `provider_request_id` and `latency_ms`, where applicable. Request IDs are generated
server-side and returned in `X-Request-ID`. Provider IDs come from OpenAI response headers.
Logs exclude prompts, generated text, images and signed attachment URLs.
