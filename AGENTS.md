Before reporting an implementation task complete, run `npm run format`, then
`npm run format:check`, `npm run lint`, `npm run typecheck` and the relevant tests.

Organize tests by the feature or source they cover; add a separate category only when
execution or infrastructure differs. Root `test/` is reserved for cross-workspace E2E tests.

Read `apps/api/ARCHITECTURE.md` before changing the Go backend.

## Agent skills

Issue tracker, triage labels and domain-doc layout: `docs/agents/`.

Production backend code belongs in `apps/api`; the web calls the generated HTTP/SSE client
and never accesses PostgreSQL directly. After changing HTTP contracts, run
`npm run check:api-generated`; after changing SQL queries, run
`npm run check:db --workspace @lambda/api`.
