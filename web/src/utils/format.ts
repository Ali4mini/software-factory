import { Run } from "../api/client";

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

export function runStatusBadgeClasses(status: string): string {
  switch (status) {
    case "running":
      return "border-cyan-500/40 bg-cyan-500/10 text-cyan-300";
    case "waiting_human":
    case "waiting_quota":
      return "border-amber-500/40 bg-amber-500/10 text-amber-300";
    case "merged":
    case "done":
    case "completed":
      return "border-emerald-500/40 bg-emerald-500/10 text-emerald-300";
    case "held_for_human":
      return "border-orange-500/40 bg-orange-500/10 text-orange-300";
    case "failed":
    case "preempted":
      return "border-rose-500/40 bg-rose-500/10 text-rose-300";
    case "cancelled":
      return "border-slate-600 bg-slate-800 text-slate-300";
    case "queued":
    default:
      return "border-slate-700 bg-slate-800/70 text-slate-300";
  }
}

export function autoMergeStatus(run: Run): {
  label: string;
  classes: string;
} {
  if (run.status === "merged") {
    return {
      label: "Auto-merged",
      classes: "border-emerald-500/30 bg-emerald-500/10 text-emerald-300",
    };
  }
  if (run.status === "held_for_human" || run.risk_level === "high") {
    return {
      label: "Held for human review",
      classes: "border-amber-500/30 bg-amber-500/10 text-amber-300",
    };
  }
  return {
    label: "Auto-merge eligible",
    classes: "border-cyan-500/30 bg-cyan-500/10 text-cyan-300",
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

export function isTerminalRunStatus(status: string): boolean {
  return (
    status === "merged" ||
    status === "cancelled" ||
    status === "failed" ||
    status === "done" ||
    status === "held_for_human"
  );
}
