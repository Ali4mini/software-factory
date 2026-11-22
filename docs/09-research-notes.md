# 09 — Research notes

Compiled 2026-11-21/22 from vendor docs, engineering blogs, and the projects'
own pages. Vendor numbers are **self-reported and unaudited** unless noted —
treat them as patterns to steal, not benchmarks to trust.

## The famous factories — patterns, not templates

| Setup | What it is | What we take from it |
| --- | --- | --- |
| **StrongDM** | The original public "software factory": agents building software with minimal human code review; reportedly ~$1,000/day/engineer in tokens | Proof the model works at the extreme; also proof of its cost. Not sized for a two-person agency. |
| **Stripe Minions** | Stripe's internal agent pipeline producing large PR volume | **Bounded fix loops** (stop after 2 failed CI rounds) and PR-as-the-gate. |
| **Spotify Honk** | Spotify's fleet-wide agent system; claims of >1,000 merged PRs/week | Fleet thinking: many small identical workers, central templates. |
| **Grok Bot (xAI)** | Lauren Tan's team; ~11,000 PRs in a month at ~0.5% revert rate (her team's figure) | The operating philosophy below — the single most relevant reference for us. |

None of these is copyable by two people: each sits on a platform team and
years of internal tooling. We steal patterns only.

## Lauren Tan (@poteto) — operating philosophy

- Her open-source toolkit **`pstack`**: 23 playbooks behind `/poteto-mode`,
  34 skills (tdd, interrogate, arena, swarm, blast-radius,
  create-verification-skill, no-comments, unslop), 24 principles, built-in
  model routing (search = haiku-class, code = sonnet-class, judgment =
  opus-class).
- Thesis: **invest in the codebase and deterministic checks first, prose
  rules last.** "Turn every correction into a deterministic check, not
  another line in agents.md."
- Verification eats most of the tokens — budget for it; it is not overhead,
  it is the product.
- (Disambiguation: the "~30,000 merged changes/day" figure sometimes quoted
  next to her name is Anthropic's internal number, not Grok Bot's.)

## Matt Pocock's skills / `/retro`

The retro pattern: after work completes, an agent reviews what happened —
friction, mistakes, repeated corrections — and proposes improvements to the
setup itself. Our retro agent ([04](04-agents-and-models.md#the-retro-agent))
is this pattern made continuous and given PR rights (with guardrails).

## OpenHands (considered as base; now a reference)

Open source, self-hosts in Docker, has an actual "Software Factory" docs
walkthrough, and can drive other harnesses as the coder. We decided to build
our own core (D10) but its sandboxing and automation patterns remain a
reference — and nothing stops a future plugin from wrapping it.

## Warp Factories (commercial reference)

Warp's cloud agent platform. Start tier free up to 10 seats (~$3.50/agent-hour
plus your inference costs) but runs only Warp's agent; your own tools/repos
need the Scale plan ($250/month/team); self-hosted workers are
Enterprise-only. Everything runs on their cloud — the opposite of our tenant
model — so it is a feature reference, not a candidate.

## open-code-review (Alibaba)

- Open-source review engine: file selection, diff-aware comment placement,
  rule engine — the plumbing that is expensive to rebuild (hence D5).
- Two modes: **native** (API-only, you pay per token) and **delegation**
  (drives an installed agent CLI — rides an existing Codex/Claude Code
  subscription). Antigravity is not officially listed for delegation.
- Alternatives noted: CodeRabbit, Greptile, Qodo, Sourcery, and the platform
  vendors' own review agents. No independent head-to-head benchmark exists;
  any choice should be re-tested on our own PRs.

## Models (snapshot, 2026-11-22 — re-verify before acting)

- Short, test-verified patch tasks: a top cheap model (DeepSeek class)
  ≈96.4% success at ~$0.10/task vs a frontier model (Opus class) ≈97% at
  ~$1.29/task. At that gap, cheap-first is obvious.
- Multi-step agentic work: the gap opens (LiveBench agentic ≈55 cheap vs
  ≈65 frontier). Hence the escalation ladder (D13, formerly D3) rather than
  cheap-only.
- General lesson: for unattended work, **harness quality matters more than
  model size** — a mediocre model in a tight verify loop beats a great model
  in a loose one.

## Platform notes for our stacks

- **Android:** fine — SDK bakes into the devcontainer image.
- **Web:** fine — the natural case.
- **iOS:** cannot build from Linux sandboxes; would need a Mac node. (Not a
  current stack; recorded so nobody promises it later.)
- **Low-level (C/C++):** no published production software factory found
  anywhere. We would be early; expect to lean harder on the verify contract
  (sanitizers, fuzz targets) than on agent cleverness.
