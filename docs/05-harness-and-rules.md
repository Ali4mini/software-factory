# 05 — Harness & rules

## Two things are both called "harness" — keep them separate

1. **The agent harness (ready-made, not ours).** The engine that runs an
   agent: its tool loop, file editing, shell access. Claude Code, Codex,
   OpenCode, Pi. We take one (or several, via adapters) and never build our
   own agent loop.
2. **The factory harness (ours, thin).** What makes runs repeatable:
   - per-project markdown rule files (conventions, do/don't),
   - the **verify commands** (below),
   - prompt/spec templates,
   - the gates, risk policy, and step definitions in `factory.yaml`.

Our code is layer 2 plus orchestration. Layer 1 is a commodity.

## The verify contract

Every project defines its verify checks in `factory.yaml`, runnable inside its
devcontainer, exiting non-zero on failure. Standard named hooks:

- **build** — compiles / bundles the project (optional / no-op for non-compiled
  stacks such as scripts or interpreted services).
- **test** — runs the project's test suite (or the meaningful subset for the
  change, defined per project).
- **lint** — formatting + lint + fast static checks (including fast security
  linters — security lives here as automatic checks, not as a heavy agent).

Projects may also declare **custom verify checks** (e.g. `typecheck`,
`sanitizers`, `e2e`, `android-lint`) alongside the standard hooks. That keeps
the interface uniform across Android, web, and low-level C/C++ stacks without
forcing dummy commands or blocking stack-specific checks.

## Specs

- A run starts from a spec: the backing GitHub issue plus the planner's refined
  version (goal, constraints, acceptance checks) stored as a file in the run
  workspace and linked from the PR.
- If the issue is ambiguous, the planner pauses the run in `waiting-human` and
  posts clarifying questions on the GitHub issue (and dashboard gate). If the
  issue is oversized, it splits work into linked child GitHub issues so each
  run stays `1 issue = 1 run = 1 PR`.
- Acceptance checks must be expressible as verify-command outcomes wherever
  possible. "Looks right" is not an acceptance check.

## Gates & risk-based merge (in order)

1. **Verify gate** — all configured verify checks (`build`, `test`, `lint`,
   plus any custom checks) green inside the sandbox.
2. **Review gate (on by default)** — independent agentic review of the diff;
   blocking findings bounce the run back to the coding step (counting toward
   the fix-loop budget).
3. **Risk & merge gate** — evaluated against `risk_policy` in `factory.yaml`:
   - Risk rules declare what requires human review: **file path globs** (e.g.
     `migrations/**`, `auth/**`, billing), **task/feature labels**, optional
     **diff-size thresholds**, and **factory config/harness files**
     (`factory.yaml`, `factory.lock`, `.devcontainer/**`, verify scripts) which
     are risky by default.
   - **Non-risky PR** + Verify, Review, and CI all green → **auto-merged** by
     the release agent (closing the linked issue).
   - **Risky PR** (or any PR flagged risky by planner/reviewer) → held for
     **human review and merge on GitHub**.

## Bounded loops

- Coding fix loop: configurable in `factory.yaml`, defaulting to max **2**
  failed verify/review rounds **per model tier**, then escalate to the next
  configured model tier (e.g. Sonnet → Opus on OAuth CLIs in Phase 0/1; cheap
  API → frontier later), then escalate to a human.
- A run that exhausts its budget stops and reports; it never loops forever and
  never silently retries.
- Every loop iteration is recorded in the SQLite event log — the retro agent
  and future benchmarking suite use retry patterns as primary signals.

## Rules files

- Rules are markdown, per project, versioned with the code they govern.
- Preference order for encoding a lesson (P2):
  1. a deterministic check (test, lint rule, verify script),
  2. a template change,
  3. a prose rule — last resort, kept short.
- When the retro agent finds the same prose rule being violated repeatedly,
  that is itself a finding: the rule should have been a deterministic check.
