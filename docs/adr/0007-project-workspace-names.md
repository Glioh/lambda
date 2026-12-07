# ADR 0007: Users Can Rename a Project Workspace at Any Time

- Status: Accepted
- Date: 2026-12-07

## Decision

A new Project Workspace is named immediately after the first words of its first Message.
The User may rename it whenever they like. An automatic title replaces the name only while
it is still that default, so it can never overwrite a name the User chose, and a failed,
timed-out or interrupted attempt simply leaves the default name in place.

`project_workspaces.name_source` records where the name came from: `default`, `generated`
or `user`. Each change is one conditional `UPDATE`: a rename sets `user` unconditionally;
an automatic title sets `generated` only `WHERE name_source = 'default'`. The row lock
makes the two atomic against each other: whichever commits second sees the first's
`name_source`, so a rename always survives a racing title. This replaces the TypeScript
API's `titleFinalized` flag.

## Why

The TypeScript API blocked manual renames until the automatic title attempt finished. If
that attempt never finished (a provider outage, a crash before it was recorded), the User
could never rename the Project Workspace. The block existed only to stop an automatic title
from overwriting a manual one, which the conditional update prevents without making the
User wait.

## Considered Options

- **Keep `titleFinalized` and block renames until the attempt ends.** Needs a timeout or
  recovery job to unstick abandoned attempts; the User waits for nothing they asked for.
- **A boolean "renamed by the User".** Cannot tell a generated title from the default, so
  a second automatic attempt (a retried first answer) would replace a generated title.
- **Track attempts (pending, failed, done).** More state with no behavior that needs it.
  An automatic title is best-effort; the default name is always usable.

## Consequences

- The web app drops its rename-disabled state (GO-10) and may show `default` names as
  "untitled" if it wants.
- Title generation (GO-08) saves through `project.Service.SetGeneratedName`, which reports
  whether its title was kept.
- Rows migrated from `title_finalized = true` become `generated`: the API never recorded
  whether those were then renamed, and `generated` is safe either way.
