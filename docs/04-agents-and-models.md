# 04 — Agents & models

## The crew menu

The full menu of agent roles. A project enables and configures the subset it
needs in `factory.yaml`; roles are plugins ([06](06-plugin-system.md)), so a
project can swap implementations or bring its own.

| Role | Job | Default |
| --- | --- | --- |
| Triage + planner (merged) | Reads the issue, asks clarifying questions (`waiting-human`) or splits oversized work into linked child issues, writes the spec | **On** |
| Coding agent | Implements inside the sandbox in a bounded verify fix loop | **On** |
| Reviewer | Independent agentic code review of the diff (e.g. built-in reviewer or `open-code-review` plugin); gates auto-merge | **On** |
| Release agent | Opens the PR linked to the issue, posts evidence, evaluates `risk_policy` — auto-merges non-risky PRs once checks + review pass, holds risky PRs for human merge | **On** |
| Security | Deeper security pass | Plug-in, rarely — fast security checks stay in verify |
| Research | Background investigation tasks | Plug-in |
| **Retro agent** | Watches past runs, finds recurring problems, improves the project's factory config/harness | **On** (off hot path) |

## The slim default (why)

An eight-agent chain costs too much latency for small projects. Our default
hot-path crew is **four steps** (`planner → coder → reviewer → release`) plus
the retro agent off the hot path. Independent agentic review is on by default
because non-risky PRs auto-merge after passing deterministic verify checks and
agentic review; heavy security or research agents remain optional plug-ins
added only when a project earns them.

## Handoffs

Agents do not chat freely. Each step consumes the previous step's persisted
artifacts (spec file, diff, verify output, review findings) from the run's
workspace and SQLite event log. Because steps are checkpointed, a preempted run
resumes from its last completed step without redoing earlier work, and every
artifact remains reproducible for retro analysis and benchmarking.

## The retro agent

The factory's self-improvement loop, modeled on Matt Pocock's `/retro` skill.

- **Inputs:** the SQLite event log and run artifacts — failures, retry counts,
  verify output, review findings, auto-merge vs. human-merge/reject/revert
  outcomes, time per step.
- **Job:** cluster recurring problems ("the coding agent keeps breaking the
  migration tests on Android projects", "the lint gate is misconfigured") and
  distinguish *agent/project* issues from *shared core* issues.
- **Outputs (preserving per-project credential isolation):**
  - Fix belongs in this project's factory config, rules, verify scripts, or
    templates → open a **PR against this project's own repo**.
  - Fix belongs in the shared core repo, or retro is unsure / it is a judgement
    call → file an **issue** (on the core repo for shared bugs, where the core
    repo's own factory can fix it; on the project repo for local judgment
    calls).
- **Guardrails:**
  - Factory config and harness files (`factory.yaml`, `factory.lock`,
    `.devcontainer/**`, verify scripts) are classified as **risky by default**,
    so retro PRs always require human review & merge and never auto-merge.
  - Cap on improvement PRs per week (configurable in `factory.yaml`; start low,
    e.g. 3).
  - One-off failures are ignored — acts on patterns (≥ N occurrences,
    configurable).
- **Triggers:** configurable schedule (e.g. nightly scan, weekly PR batch)
  **plus** manual on-demand trigger from CLI or dashboard
  (`factory retro run`). Never on a task's critical path.

## Model policy & empirical benchmarking

- **Per-role assignment in config:** Planner, coder, reviewer, and retro each
  declare their harness and model(s) freely in `factory.yaml`. There is **no
  rigid `reviewer ≥ coder` hierarchy check** in the core.
- **Phase 0/1 (OAuth subscriptions first):** Starts with Claude Code / Codex
  CLI on existing flat-rate OAuth subscriptions, escalating across CLI
  `--model` tiers (e.g. Sonnet → Opus or mini → full) inside the same bounded
  loop.
- **API-backed cheap-first (added later):** Once API-backed adapters
  (OpenCode / Pi / direct API) are added, coding runs can start on a fast,
  cheap model behind strong verify checks and escalate to frontier models only
  when needed (see snapshot in [09](09-research-notes.md)).
- **Bounded fix loop:** Configurable in `factory.yaml`, defaulting to max **2**
  failed verify/review rounds per model tier, then escalate to the next tier,
  then escalate to a human.
- **Empirical per-agent model benchmarking (planned):** Rather than guessing or
  hardcoding vendor rankings, we plan to add a benchmarking capability that
  replays and evaluates candidate models **per agent role** against our own
  historical runs and PRs (using role-specific benchmarks for planner, coder,
  reviewer, and retro).

## Harness policy

Any harness that implements the adapter interface can drive any role. The
factory defines steps, verify checks, review gates, and risk rules; the harness
is an execution detail. Switching harness or model per role is a config PR, and
retro + benchmark data tells us whether the change helped.

| Harness (`factory.yaml`) | CLI | Billing / Auth | Notes |
| --- | --- | --- | --- |
| `claude-code` | `claude --print` | Claude subscription OAuth or LLM proxy | Supports `--mcp-config`, `--max-turns`, JSON output |
| `codex` | `codex exec` | ChatGPT/Codex subscription OAuth or LLM proxy | Ephemeral non-interactive exec with JSONL output |
| `antigravity` | `agy -p` | Google AI Pro subscription OAuth (`~/.gemini/antigravity-cli/`) | Official `agy` CLI only; NDJSON `stream-json` output; 5-hour refresh / weekly cap pauses runs in `waiting_quota` (`waiting: Antigravity quota`) instead of failing |
| `cursor` | `agent -p` | `CURSOR_API_KEY` (preferred) or `agent login` (`~/.cursor`) | **Composer 2.5** (coder, standard variant) and **Grok 4.7** (planner and escalation); see `examples/factory.cursor.yaml`. Weekly Cursor-models pool shared with the editor. The CLI defaults both to Fast (Composer 2.5 Fast is 6×); config pins the standard id, and a `-fast` id is an explicit opt-in. Pool exhaustion parks the run as `waiting: Cursor pool`. |
| `opencode` | `opencode run` | API keys via built-in LLM proxy | Cheap-first / multi-provider API models |
| `pi` | `pi --print` | API keys via built-in LLM proxy | Lightweight API-backed coding agent |
