Before reporting an implementation task complete, run `npm run format`, then
`npm run format:check`, `npm run lint`, `npm run typecheck` and the relevant tests.

Organize tests by the feature or source they cover; add a separate category only when
execution or infrastructure differs. Root `test/` is reserved for cross-workspace E2E tests.

Read `apps/api/ARCHITECTURE.md` before changing the Go backend.

## Agent skills

Issue tracker, triage labels and domain-doc layout: `docs/agents/`.
