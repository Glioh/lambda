# AH4.4 local interface follow-up

The owner directed future agent evaluations toward a stronger coding/reasoning model after
the [diagnostic pilot](agent-harness-ah44-diagnostic-results.md), while continuing current
issue/milestone work. This records the future model direction; it does not choose a replacement
snapshot, authorize another paid pilot or establish that model promotion fixes every failure.

The next local candidate clarifies the existing tool descriptions:

- `codemode` accepts an async function body, requires an outer return, and requires any async
  helper to be returned/awaited. Its bridge methods are synchronous. It permits one execution
  for the whole run, containing at most three nested read calls, including fan-out.
- `fixture.v1.records` returns an object containing `records`, rather than an array at its root.
  Array operations apply to `result.records`.

These are interface explanations of existing behavior. Runtime execution, argument schemas,
task prompts, fixture data, exact-answer/read graders and resource limits are unchanged. The
frozen pilot reports/claims, manifest and original prompt-source file are preserved. The
already-consumed GPT-4o-mini runner is not silently changed to a different model. A future
comparison needs a new frozen model/candidate/budget packet; no new paid operation occurs here.

AH4.4 remains open for a successful matched evaluation and ratified acceptance thresholds.
AH5.1 remains dependent on that qualification in #104; it may be inspected or prepared locally,
but is not declared implementation-ready merely because a stronger model is planned. No
production Code Mode, paid-agent availability or durable behavior is enabled by this follow-up.
