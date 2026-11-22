# 05 — Harness & rules

## Two things are both called "harness" — keep them separate

1. **The agent harness (ready-made, not ours).** The engine that runs an
   agent: its tool loop, file editing, shell access. Claude Code, Codex,
   OpenCode, Pi. We take one (or several, via adapters) and never build our
   own agent loop.
2. **The factory harness (ours, thin).** What makes runs repeatable:
   - per-project markdown rule files (conventions, do/don't),
   - the **verify script** (below),
   - prompt/spec templates,
   - the gates and step definitions in the factory config.

Our code is layer 2 plus orchestration. Layer 1 is a commodity.

## The verify contract

Every project implements the same three commands, runnable inside its
devcontainer, exiting non-zero on failure:

- **build** — the project compiles / bundles.
- **test** — the project's test suite (or the meaningful subset for the
  change, defined per project).
- **lint** — formatting + lint + fast static checks (including fast security
  linters — security lives here as automatic checks, not as an agent).

The factory only ever calls these three. That is how one factory drives an
Android app, a web app, and a C++ tool identically. A project that cannot
provide all three is not ready for the factory — providing them is part of
onboarding a project.

## Specs

- A run starts from a spec: the issue text plus the planner's refined version
  (goal, constraints, acceptance checks) stored as a file in the run
  workspace and linked from the PR.
- Acceptance checks must be expressible as verify-command outcomes wherever
  possible. "Looks right" is not an acceptance check.

## Gates (in order)

1. **Verify gate** — build + test + lint all green inside the sandbox.
2. **Review gate** (optional plugin) — independent review of the diff;
   blocking findings bounce the run back to the coding step (counts toward
   the fix-loop budget).
3. **Human gate** — the PR. A human merges or closes. No auto-merge, ever.

## Bounded loops

- Coding fix loop: max **2** failed verify rounds per model tier, then
  escalate (cheap → frontier → human). A run that exhausts its budget stops
  and reports; it never loops forever and never silently retries.
- Every loop iteration is an event in the log — the retro agent uses retry
  patterns as its main signal.

## Rules files

- Rules are markdown, per project, versioned with the code they govern.
- Preference order for encoding a lesson (P2):
  1. a deterministic check (test, lint rule, script),
  2. a template change,
  3. a prose rule — last resort, kept short.
- When the retro agent finds the same prose rule being violated repeatedly,
  that is itself a finding: the rule should have been a check.
