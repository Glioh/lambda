<!-- intent-skills:start -->
## Skill Loading

Before editing files for a substantial task:
- Run `npx @tanstack/intent@latest list` from the workspace root to see available local skills.
- If a listed skill matches the task, run `npx @tanstack/intent@latest load <package>#<skill>` before changing files.
- Use the loaded `SKILL.md` guidance while making the change.
- Monorepos: when working across packages, run the skill check from the workspace root and prefer the local skill for the package being changed.
- Multiple matches: prefer the most specific local skill for the package or concern you are changing; load additional skills only when the task spans multiple packages or concerns.
<!-- intent-skills:end -->

## Test ownership

- TypeScript workspaces: production code lives in the workspace's `src/`; tests live in that workspace's `test/`.
- Go code follows Go conventions: `*_test.go` files sit beside the code they test. Black-box HTTP tests for the Go API live in `apps/api/test/`.
- Organize tests primarily by feature/source ownership; create separate categories only when execution or infrastructure differs.
- Root `test/` is reserved for true cross-workspace E2E/system tests.
- Test scripts should use discovery instead of explicit test-file inventories.

# Code formatting

Prettier owns supported non-Go files. `gofmt` owns Go files. The root `format` and
`format:check` scripts run both formatters.

After modifying supported source files:

1. Run `npm run format`.
2. Run `npm run format:check`.
3. Do not manually fight or override Prettier or gofmt formatting.
4. Do not finish a coding task while `npm run format:check` fails.

Before reporting completion of an implementation task, run:

- `npm run format:check`
- `npm run lint`
- `npm run typecheck`
- relevant tests

If formatting fails, run `npm run format` and re-run the checks.

## Go backend architecture

Read `apps/api/ARCHITECTURE.md` before modifying the Go backend. It is the canonical package
ownership and feature placement guide.

- HTTP handlers: `apps/api/internal/httpapi/<domain>.go` or `<domain>_<capability>.go`.
- Product behavior: the owning domain package; chat owns Messages, completion policy and
  title generation; project stores the name. Attachment is a separate domain.
- Handwritten SQL: `internal/database/queries/<domain>/`; generated sqlc:
  `internal/<domain>/internal/<domain>db/`. Never edit generated code or bypass another
  domain's persistence invariants. Regenerate with `npm run generate:db --workspace @lambda/api`.
- Wire external adapters and services in `cmd/api`. Use explicit dependencies and keep
  request state local.
- Share a transaction across participating domains when atomicity is necessary. No
  long-lived transactions across inference or streams.
- Extend existing files by default. Justify new packages, avoid speculative abstractions,
  and update the architecture ownership map when a convention changes.
- Choose test techniques (fuzz, Rapid property, synctest, goleak, race) by failure mode, following
  `apps/api/ARCHITECTURE.md` §13 "Choosing test techniques".
- Colocate tests. Database tests need `TEST_DATABASE_URL` (start one with
  `npm run db:up --workspace @lambda/api`); CI also runs `go test -race`. Report actual
  results, blockers and deviations.

## Agent skills

### Issue tracker

Issues and specs live in GitHub Issues; use the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Use `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, and `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context layout: root `CONTEXT.md` and `docs/adr/`. See `docs/agents/domain.md`.
