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
The legacy API remains independently runnable with `npm run dev:api-legacy`.

This project uses [`next/font`](https://nextjs.org/docs/app/building-your-application/optimizing/fonts) to automatically optimize and load [Geist](https://vercel.com/font), a new font family for Vercel.

## API structure

The web uses the Go API in `apps/api` for Project Workspaces, Chats, completion streams,
Credits and attachment capabilities. The Next.js proxy forwards authenticated resource
requests using a server-held WorkOS access token. Chat history and completions use canonical
Chat UUIDs; Project Workspace IDs remain navigation and naming identifiers.
Fastify remains independently runnable in `apps/api-legacy`; both APIs default to port 4000.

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

Until GO-10 the legacy Fastify API and the web app still use Prisma, whose `db push`
would drop tables it doesn't know. So the legacy schema lives in a separate database on
the same server:

| Database | Used by | Configured in |
| --- | --- | --- |
| `lambda` | Go API | root `.env` |
| `lambda_legacy` | Legacy API, Prisma CLI | root `.env.legacy` (overrides `.env`) |
| `lambda_legacy` | Web app's Prisma (chat route) | `apps/web/.env` |

```sh
npm run db:up --workspace @lambda/api
docker exec lambda-api-postgres-1 psql -U lambda -c "CREATE DATABASE lambda_legacy"
# root .env:        DATABASE_URL="postgresql://lambda:lambda@localhost:55433/lambda"
# root .env.legacy: DATABASE_URL="postgresql://lambda:lambda@localhost:55433/lambda_legacy"
# apps/web/.env:    DATABASE_URL="postgresql://lambda:lambda@localhost:55433/lambda_legacy"
DATABASE_URL=postgresql://lambda:lambda@localhost:55433/lambda npm run db:migrate --workspace @lambda/api
npx prisma db push --skip-generate   # legacy schema; reads .env.legacy
```

Database tests create and drop their own database on the server in `TEST_DATABASE_URL`;
they skip when it is unset locally and fail when it is unset in CI:

```sh
TEST_DATABASE_URL=postgresql://lambda:lambda@localhost:55433/lambda npm test --workspace @lambda/api
```

### Generated API client

`npm run generate:api` exports Go's code-first Huma OpenAPI, validates it with Redocly,
and generates Kubb output in `packages/api-client/src/generated-go`. It also maintains
the legacy OpenAPI and client in `src/generated`, which the web app continues to use
until GO-10. `npm run check:api-generated` checks generation and client compatibility;
CI rejects uncommitted generated output for both APIs.

### Checks

Run `npm run format`, `npm run format:check`, `npm run lint`, `npm run typecheck`, and
`npm test` from the root. These cover TypeScript and Go: Prettier/gofmt,
ESLint/golangci-lint, TypeScript/go vet/go build, and both test suites. Air and
golangci-lint run via pinned `go run` commands; no global installation is needed.
CI installs Go and provides PostgreSQL for backend tests. The benchmark launcher still
uses the legacy Fastify server; the Go benchmark mode comes with the later migration.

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
The web remains on the legacy completion path while its Chat-ID cutover is pending.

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
older images become text markers. The legacy web upload UI switches during the Go cutover.

The hourly sweep expires unattached metadata and orphan objects after a 24-hour grace
period. Database deletions commit before best-effort object cleanup. Failed object deletes
are retried by the sweep; replace it with retryable jobs when a queue is introduced.

For live storage verification, set `RUN_R2_TESTS=1` and run
`npm run test:r2 --workspace @lambda/api` (PowerShell: `$env:RUN_R2_TESTS='1'`).
Ordinary tests use an in-memory object store and need no R2 credentials.
