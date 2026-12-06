# Lambda

Lambda uses npm workspaces for its independently runnable web and API applications.

## Getting Started

Use Node.js 24 LTS and Go 1.27.4, install dependencies, then start the web app with
the legacy Fastify API:

```bash
npm install
npm run dev
```

Web runs at [http://localhost:3000](http://localhost:3000). API runs at
[http://localhost:4000](http://localhost:4000), with health available at
`GET /api/health`.

Run either application independently with `npm run dev:web` or `npm run dev:api-legacy`.
`npm run dev:api` starts the Go API, which only serves health until the GO-10 cutover.

This project uses [`next/font`](https://nextjs.org/docs/app/building-your-application/optimizing/fonts) to automatically optimize and load [Geist](https://vercel.com/font), a new font family for Vercel.

## API structure

The backend is being rewritten in Go in `apps/api`; Fastify remains runnable in
`apps/api-legacy` until the GO-10 cutover. The Go scaffold currently serves
`GET /api/health`, `/openapi.json`, and Huma's `/docs`. Application routes still use
Fastify, so `npm run dev` pairs the web app with `apps/api-legacy`. Stop it before
running `npm run dev:api` because both APIs default to port 4000.

Install Go 1.27.4 alongside Node.js 24. `npm run dev:api` uses the pinned Air version
for live reload and loads the root `.env`. `npm run start --workspace @lambda/api`
runs Go without reload using the process environment. `API_HOST` / `API_PORT` override
`HOST` / `PORT` (defaults: `localhost:4000`); `LOG_LEVEL` defaults to `info`.

| Location in `apps/api` | Responsibility |
| --- | --- |
| `cmd/api/` | Environment, structured slog logging, signals, and startup |
| `cmd/openapi/` | Export the registered Huma API without starting a server |
| `internal/api/` | net/http router, Huma operations, and contracts |
| `internal/config/` | Environment configuration and validation |
| `internal/server/` | HTTP timeouts and graceful shutdown |
| `test/` | Black-box HTTP tests |

Go unit tests sit beside their code as `*_test.go`. TypeScript tests stay in each
workspace's `test/`. Services, repositories, and integrations will be added as their
migration steps need them. See `CONTEXT.md` and `docs/adr/` for domain and architecture.

`npm run generate:api` exports Go's code-first Huma OpenAPI, validates it with Redocly,
and generates Kubb output in `packages/api-client/src/generated-go`. It also maintains
the legacy OpenAPI and client in `src/generated`, which the web app continues to use
until GO-10. `npm run check:api-generated` checks generation and client compatibility;
CI rejects uncommitted generated output for both APIs.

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
