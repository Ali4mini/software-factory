# 04 — Agents & models

## The crew menu

The full menu of agent roles. A project enables the subset it needs in its
config; roles are plugins ([06](06-plugin-system.md)), so a project can also
bring its own.

| Role | Job | Default |
| --- | --- | --- |
| Triage + planner (merged) | Reads the issue, asks for / writes the spec, splits work | **On** |
| Coding agent | Implements inside the sandbox, with the test loop built in | **On** |
| Release agent | Opens the draft PR, posts evidence, links the issue | **On** |
| Reviewer | Independent code review of the diff (e.g. open-code-review in delegation mode) | Plug-in, per project |
| Security | Deeper security pass | Plug-in, rarely — checks stay automatic |
| Research | Background investigation tasks | Plug-in |
| **Retro agent** | Watches past runs, finds recurring problems, improves the factory itself | **On** (see below) |

## The slim default (why)

An eight-agent chain costs latency: every handoff waits on the previous
agent. Our projects are small with few failing parts, so the default crew is
three agents (planner, coder, release) plus the retro agent running off the
hot path. Rough expectations from the design discussion: ~20–40 minutes per
task on the slim crew versus ~60–120 minutes on a full chain. Optional agents
are added per project only when a real need shows up.

## Handoffs

Agents do not chat freely. Each step consumes the previous step's artifacts
(spec file, diff, verify output) from the run's workspace and the event log.
That keeps runs reproducible, makes the retro agent's analysis possible, and
keeps latency predictable.

## The retro agent

The factory's self-improvement loop, modeled on Matt Pocock's `/retro` skill.

- **Inputs:** the event log and run artifacts — failures, retry counts, gate
  results, review comments, human merge/reject decisions, time per step.
- **Job:** cluster recurring problems ("the coding agent keeps breaking the
  migration tests on Android projects", "the lint gate is misconfigured in
  the factory template") and distinguish *agent* issues from *factory*
  issues.
- **Outputs:**
  - A fix needs code/config → open a **PR against the factory's own config or
    the core repo**, through the same gates as any run, human merge only.
  - It is unsure, or the fix is a judgement call → open an **issue** with the
    evidence instead.
- **Guardrails:**
  - Cap on improvement PRs per week (config; start low, e.g. 3).
  - Never merges its own PRs; never bypasses gates.
  - One-off failures are ignored — it acts on patterns (≥ N occurrences,
    threshold in config).
- **Cadence:** scheduled (nightly scan, weekly PR batch) — it is never on a
  task's critical path.

## Model policy

- **Cheap model first.** Most coding runs start on a fast, cheap model behind
  a strong verify command.
- **Bounded fix loop.** Max **2** failed verify rounds on the cheap model,
  then escalate to a frontier model, then to a human. (Stripe's Minions stop
  after 2 failed CI rounds too — see [09](09-research-notes.md).)
- **Reviewer ≥ coder.** The reviewing model is never weaker than the model
  that wrote the code.
- **Per-role assignment in config.** Planner / coder / reviewer / retro each
  name their model in the project config; changing models is a config PR.
- **Why this is safe:** the verify command and the human merge gate catch
  what the cheap model misses. Research snapshot (2026-11-22, see
  [09](09-research-notes.md)): on short verified patch tasks a top cheap
  model scored ≈96% at ~$0.10/task vs ≈97% at ~$1.29 for a frontier model;
  on long multi-step agentic work the gap widens — hence escalation, not
  cheap-only.

## Harness policy

Any harness that implements the adapter interface can drive any role
(Claude Code, Codex, OpenCode, Pi today). The factory defines steps and
gates; the harness is an execution detail. Switching harness per role is a
config change, and the retro agent's data is what tells us if a switch helped.
