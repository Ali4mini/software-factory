import { FactoryEvent, Run, Step, SubscriptionUsage } from "../api/client";

export function sanitizeExternalUrl(raw?: string | null): string | null {
  if (!raw) {
    return null;
  }
  const trimmed = raw.trim();
  if (!trimmed) {
    return null;
  }
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "https:" || parsed.protocol === "http:") {
      return parsed.toString();
    }
    return null;
  } catch {
    return null;
  }
}

export function formatCostUSD(usd?: number | null): string {
  if (usd === undefined || usd === null || !Number.isFinite(usd) || usd <= 0) {
    return "Subscription / N/A";
  }
  if (usd < 0.01) {
    return `$${usd.toFixed(4)}`;
  }
  return `$${usd.toFixed(2)}`;
}

export function formatCostOrSubscription(
  usd: number | null | undefined,
  subscriptions: SubscriptionUsage[],
  options?: { harness?: string | null; includeUsage?: boolean; includeSecondary?: boolean }
): string {
  if (usd !== undefined && usd !== null && Number.isFinite(usd) && usd > 0) {
    return formatCostUSD(usd);
  }
  if (!subscriptions || subscriptions.length === 0) {
    return "Subscription / N/A";
  }
  const targetHarness = options?.harness?.trim().toLowerCase();
  const matched =
    (targetHarness
      ? subscriptions.find(
          (s) => s.provider.toLowerCase() === targetHarness && !s.error
        )
      : undefined) ?? subscriptions.find((s) => !s.error);
  if (!matched) {
    return "Subscription / N/A";
  }
  if (!options?.includeUsage) {
    return matched.label;
  }
  const primary = matched.windows[0];
  const secondary = matched.windows[1];
  if (!primary) {
    return matched.label;
  }
  const primaryRem = Math.max(0, Math.round(100 - primary.used_percent));
  const parts = [
    matched.label,
    `${primaryRem}% ${primary.label.replace(/\s*window$/i, "")} left`,
  ];
  if (options?.includeSecondary && secondary) {
    const secondaryRem = Math.max(0, Math.round(100 - secondary.used_percent));
    parts.push(
      `${secondaryRem}% ${secondary.label.replace(/\s*window$/i, "")} left`
    );
  }
  return parts.join(" · ");
}

export function formatTokenCount(total?: number | null): string {
  if (total === undefined || total === null || !Number.isFinite(total)) {
    return "0";
  }
  return Math.max(0, Math.round(total)).toLocaleString("en-US");
}

export function formatDuration(
  startedAt?: string | null,
  finishedAt?: string | null
): string {
  if (!startedAt) {
    return "—";
  }
  const startMs = Date.parse(startedAt);
  if (Number.isNaN(startMs)) {
    return "—";
  }
  const endMs = finishedAt ? Date.parse(finishedAt) : Date.now();
  if (Number.isNaN(endMs)) {
    return "—";
  }
  const diffSec = Math.max(0, Math.floor((endMs - startMs) / 1000));
  if (diffSec < 60) {
    return `${diffSec}s`;
  }
  const mins = Math.floor(diffSec / 60);
  const secs = diffSec % 60;
  if (mins < 60) {
    return `${mins}m ${secs}s`;
  }
  const hours = Math.floor(mins / 60);
  const remMins = mins % 60;
  return `${hours}h ${remMins}m`;
}

export function formatTimestamp(raw?: string | null): string {
  if (!raw) {
    return "—";
  }
  const parsed = Date.parse(raw);
  if (Number.isNaN(parsed)) {
    return raw;
  }
  return new Date(parsed).toLocaleString();
}

export function formatRelativeTime(raw?: string | null): string {
  if (!raw) {
    return "—";
  }
  const parsed = Date.parse(raw);
  if (Number.isNaN(parsed)) {
    return raw;
  }
  const diffSec = Math.max(0, Math.floor((Date.now() - parsed) / 1000));
  if (diffSec < 60) {
    return `${diffSec}s ago`;
  }
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) {
    return `${mins}m ago`;
  }
  const hours = Math.floor(mins / 60);
  if (hours < 24) {
    return `${hours}h ago`;
  }
  const days = Math.floor(hours / 24);
  return `${days}d ago`;
}

export function runStatusLabel(status: string): string {
  switch (status) {
    case "queued":
      return "Queued";
    case "running":
      return "Running";
    case "waiting_human":
      return "Waiting for you";
    case "waiting_quota":
      return "Quota wait";
    case "preempted":
      return "Preempted";
    case "merged":
      return "Merged";
    case "held_for_human":
      return "Held";
    case "failed":
      return "Failed";
    case "cancelled":
      return "Cancelled";
    case "done":
      return "Done";
    case "completed":
      return "Completed";
    default:
      return status;
  }
}

export function runStatusBadgeClasses(status: string): string {
  switch (status) {
    case "running":
      return "border-[#38BDF8]/30 bg-[#38BDF8]/10 text-[#38BDF8]";
    case "waiting_human":
      return "border-[#B4F224]/45 bg-[#B4F224]/15 text-[#B4F224]";
    case "waiting_quota":
      return "border-amber-500/35 bg-amber-500/10 text-amber-300";
    case "held_for_human":
    case "preempted":
      return "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]";
    case "merged":
    case "done":
    case "completed":
      return "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]";
    case "failed":
      return "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]";
    case "cancelled":
      return "border-[#3F3F46] bg-[#18181B] text-[#71717A]";
    case "queued":
    default:
      return "border-[#26262A] bg-[#18181B] text-[#A1A1AA]";
  }
}

export function runStatusDotClass(status: string): string {
  switch (status) {
    case "running":
      return "bg-[#38BDF8] animate-pulse";
    case "waiting_human":
      return "bg-[#B4F224]";
    case "waiting_quota":
    case "held_for_human":
    case "preempted":
      return "bg-[#FBBF24]";
    case "merged":
    case "done":
    case "completed":
      return "bg-[#34D399]";
    case "failed":
      return "bg-[#F87171]";
    case "cancelled":
    case "queued":
    default:
      return "bg-[#71717A]";
  }
}

export function autoMergeStatus(run: Run): {
  label: string;
  classes: string;
} {
  if (run.status === "merged") {
    return {
      label: "Auto-merged",
      classes: "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]",
    };
  }
  if (run.status === "held_for_human" || run.risk_level === "high") {
    return {
      label: "Held for human review",
      classes: "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]",
    };
  }
  return {
    label: "Auto-merge eligible",
    classes: "border-[#26262A] bg-[#18181B] text-[#A1A1AA]",
  };
}

export function extractStepSummary(summaryJson?: string | null): string | null {
  if (!summaryJson) {
    return null;
  }
  try {
    const parsed = JSON.parse(summaryJson);
    if (parsed && typeof parsed === "object" && typeof parsed.summary === "string") {
      const trimmed = parsed.summary.trim();
      return trimmed.length > 0 ? trimmed : null;
    }
  } catch {
    return null;
  }
  return null;
}

export interface GateQuestionItem {
  question: string;
  options: string[];
}

export interface GatePromptInfo {
  questions: GateQuestionItem[];
  summary?: string;
}

function parseGatePayload(parsed: Record<string, unknown>): GatePromptInfo | null {
  const items: GateQuestionItem[] = [];
  const optionsByQuestion = new Map<string, string[]>();

  if (Array.isArray(parsed.question_options)) {
    for (const rawItem of parsed.question_options) {
      if (!rawItem || typeof rawItem !== "object") continue;
      const obj = rawItem as Record<string, unknown>;
      const q = typeof obj.question === "string" ? obj.question.trim() : "";
      if (!q) continue;
      const opts = Array.isArray(obj.options)
        ? obj.options
            .filter((o): o is string => typeof o === "string" && o.trim() !== "")
            .map((o) => o.trim())
        : [];
      optionsByQuestion.set(q, opts);
      items.push({ question: q, options: opts });
    }
  }

  if (Array.isArray(parsed.questions)) {
    for (const rawQ of parsed.questions) {
      if (typeof rawQ === "string") {
        const q = rawQ.trim();
        if (!q) continue;
        if (!items.some((item) => item.question === q)) {
          items.push({ question: q, options: optionsByQuestion.get(q) ?? [] });
        }
      } else if (rawQ && typeof rawQ === "object") {
        const obj = rawQ as Record<string, unknown>;
        const q = typeof obj.question === "string" ? obj.question.trim() : "";
        if (!q) continue;
        const opts = Array.isArray(obj.options)
          ? obj.options
              .filter((o): o is string => typeof o === "string" && o.trim() !== "")
              .map((o) => o.trim())
          : optionsByQuestion.get(q) ?? [];
        if (!items.some((item) => item.question === q)) {
          items.push({ question: q, options: opts });
        }
      }
    }
  }

  if (items.length === 0) {
    const candidate =
      parsed.question ?? parsed.prompt ?? parsed.reason ?? parsed.message;
    if (typeof candidate === "string" && candidate.trim() !== "") {
      items.push({ question: candidate.trim(), options: [] });
    }
  }

  const summary =
    typeof parsed.summary === "string" && parsed.summary.trim() !== ""
      ? parsed.summary.trim()
      : undefined;

  if (items.length === 0 && !summary) {
    return null;
  }
  return { questions: items, summary };
}

export function extractGateQuestions(
  events: FactoryEvent[],
  steps?: Step[]
): GatePromptInfo {
  for (let i = events.length - 1; i >= 0; i--) {
    const ev = events[i];
    if (
      ev.event_type.includes("waiting_human") ||
      ev.event_type.includes("human_gate") ||
      ev.event_type.includes("clarification")
    ) {
      if (!ev.payload_json) continue;
      try {
        const parsed = JSON.parse(ev.payload_json) as Record<string, unknown>;
        const info = parseGatePayload(parsed);
        if (info && info.questions.length > 0) {
          return info;
        }
      } catch {
        // ignore malformed JSON
      }
    }
  }

  if (steps) {
    for (let i = steps.length - 1; i >= 0; i--) {
      const step = steps[i];
      if (step.status === "waiting_human" && step.summary_json) {
        try {
          const parsed = JSON.parse(step.summary_json) as Record<string, unknown>;
          const info = parseGatePayload(parsed);
          if (info && info.questions.length > 0) {
            return info;
          }
        } catch {
          // ignore malformed JSON
        }
      }
    }
  }

  return { questions: [] };
}

export function extractGateQuestion(events: FactoryEvent[]): string | null {
  const info = extractGateQuestions(events);
  if (info.questions.length > 0) {
    return info.questions.map((q) => q.question).join("\n");
  }
  return info.summary ?? null;
}

export function isTerminalRunStatus(status: string): boolean {
  return (
    status === "merged" ||
    status === "cancelled" ||
    status === "failed" ||
    status === "done" ||
    status === "held_for_human"
  );
}

export function formatResetCountdown(seconds?: number | null): string {
  if (seconds === undefined || seconds === null || !Number.isFinite(seconds) || seconds <= 0) {
    return "soon";
  }
  const totalMinutes = Math.round(seconds / 60);
  if (totalMinutes < 60) {
    return `${Math.max(1, totalMinutes)}m`;
  }
  const totalHours = Math.floor(totalMinutes / 60);
  const mins = totalMinutes % 60;
  if (totalHours < 24) {
    return mins > 0 ? `${totalHours}h ${mins}m` : `${totalHours}h`;
  }
  const days = Math.floor(totalHours / 24);
  const hours = totalHours % 24;
  return hours > 0 ? `${days}d ${hours}h` : `${days}d`;
}
