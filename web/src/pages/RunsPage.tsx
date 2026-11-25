import { useEffect, useMemo, useState } from "react";
import {
  Activity,
  AlertTriangle,
  ExternalLink,
  GitBranch,
  GitPullRequest,
  Inbox,
  Plus,
  Search,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import {
  CrewConfig,
  Run,
  SubscriptionUsage,
  WidgetPanel,
  fetchRuns,
  fetchSubscriptionUsage,
  fetchWidgets,
} from "../api/client";
import { LiveAgentDrawer } from "../components/LiveAgentDrawer";
import { PipelineProgress } from "../components/PipelineProgress";
import { StatusPill } from "../components/StatusPill";
import {
  autoMergeStatus,
  formatCostOrSubscription,
  formatCostUSD,
  formatDuration,
  formatResetCountdown,
  formatTokenCount,
  sanitizeExternalUrl,
} from "../utils/format";

export interface RunsPageProps {
  runs?: Run[];
  onSelectRun: (runId: string) => void;
  refreshTrigger?: number;
  crew?: CrewConfig | null;
  onNewTask?: () => void;
}

const STATUS_CHIPS: Array<{ value: string; label: string }> = [
  { value: "all", label: "All" },
  { value: "queued", label: "Queued" },
  { value: "running", label: "Running" },
  { value: "waiting_human", label: "Waiting for you" },
  { value: "preempted", label: "Preempted" },
  { value: "merged", label: "Merged" },
  { value: "held_for_human", label: "Held" },
  { value: "failed", label: "Failed" },
  { value: "cancelled", label: "Cancelled" },
];

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function renderCellValue(value: unknown): string {
  if (value === null || value === undefined) {
    return "—";
  }
  if (
    typeof value === "string" ||
    typeof value === "number" ||
    typeof value === "boolean"
  ) {
    return String(value);
  }
  return JSON.stringify(value);
}

function resolveRunModel(run: Run, crew?: CrewConfig | null): string | null {
  if (!crew) return null;
  const step = run.current_step.trim().toLowerCase();
  const role =
    step === "spec" || step === "planner"
      ? crew.planner
      : step === "build" || step === "code" || step === "coder"
        ? crew.coder
        : step === "review" || step === "reviewer"
          ? crew.reviewer
          : null;
  if (!role || !role.tiers || role.tiers.length === 0) {
    return null;
  }
  const tier = role.tiers[run.current_tier] ?? role.tiers[0];
  return tier?.model || null;
}

function DeclarativeWidgetBody({ panel }: { panel: WidgetPanel }) {
  if (panel.error) {
    return (
      <div className="flex items-start gap-2 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 p-3 text-xs text-[#F87171]">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
        <span>{panel.error}</span>
      </div>
    );
  }

  const { kind, data } = panel;

  if (kind === "table" && isRecord(data) && Array.isArray(data.rows)) {
    const rows = data.rows;
    const columns = Array.isArray(data.columns)
      ? data.columns.map(String)
      : rows.length > 0 && isRecord(rows[0])
        ? Object.keys(rows[0])
        : [];
    return (
      <div className="overflow-x-auto">
        <table className="w-full text-left text-xs">
          {columns.length > 0 && (
            <thead>
              <tr className="border-b border-[#26262A] text-[#71717A]">
                {columns.map((col) => (
                  <th key={col} className="px-2 py-1.5 font-medium">
                    {col}
                  </th>
                ))}
              </tr>
            </thead>
          )}
          <tbody className="divide-y divide-[#26262A]/70">
            {rows.map((row, idx) => {
              const cells = Array.isArray(row)
                ? row
                : isRecord(row)
                  ? columns.map((c) => row[c])
                  : [row];
              return (
                <tr key={idx} className="text-[#EDEDED]">
                  {cells.map((cell, cIdx) => (
                    <td key={cIdx} className="px-2 py-1.5 font-mono tabular-nums">
                      {renderCellValue(cell)}
                    </td>
                  ))}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    );
  }

  if (
    (kind === "list" || Array.isArray(data)) &&
    (Array.isArray(data) || (isRecord(data) && Array.isArray(data.items)))
  ) {
    const items = Array.isArray(data) ? data : (data.items as unknown[]);
    return (
      <ul className="space-y-1.5 text-xs text-[#EDEDED]">
        {items.map((item, idx) => (
          <li
            key={idx}
            className="flex items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5"
          >
            {isRecord(item) ? (
              <>
                <span className="font-medium text-[#EDEDED]">
                  {renderCellValue(item.label ?? item.name ?? item.title ?? idx)}
                </span>
                <span className="font-mono tabular-nums text-[#A1A1AA]">
                  {renderCellValue(item.value ?? item.status ?? "")}
                </span>
              </>
            ) : (
              <span>{renderCellValue(item)}</span>
            )}
          </li>
        ))}
      </ul>
    );
  }

  if (isRecord(data)) {
    const entries = Object.entries(data);
    if (entries.length === 0) {
      return <p className="text-xs text-[#71717A]">No metrics reported.</p>;
    }
    if (kind === "status" || kind === "badges") {
      return (
        <div className="flex flex-wrap gap-2">
          {entries.map(([key, val]) => (
            <span
              key={key}
              className="inline-flex items-center gap-1.5 rounded-full border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 text-xs"
            >
              <span className="text-[#71717A]">{key}:</span>
              <span className="font-mono font-medium tabular-nums text-[#EDEDED]">
                {renderCellValue(val)}
              </span>
            </span>
          ))}
        </div>
      );
    }
    return (
      <div className="grid gap-2 sm:grid-cols-2">
        {entries.map(([key, val]) => (
          <div
            key={key}
            className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2"
          >
            <div className="truncate font-mono text-[10px] uppercase tracking-wider text-[#71717A]">
              {key.replace(/_/g, " ")}
            </div>
            <div className="mt-1 font-mono text-base font-semibold tabular-nums text-[#EDEDED]">
              {renderCellValue(val)}
            </div>
          </div>
        ))}
      </div>
    );
  }

  if (data === undefined || data === null) {
    return <p className="text-xs text-[#71717A]">No data available.</p>;
  }

  return (
    <pre className="overflow-x-auto rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs text-[#A1A1AA]">
      {renderCellValue(data)}
    </pre>
  );
}

export function RunsPage({
  runs: propRuns,
  onSelectRun,
  refreshTrigger,
  crew,
  onNewTask,
}: RunsPageProps) {
  const [localRuns, setLocalRuns] = useState<Run[]>(propRuns ?? []);
  const [loadingRuns, setLoadingRuns] = useState<boolean>(
    propRuns === undefined
  );
  const [runsError, setRunsError] = useState<string | null>(null);

  const [widgets, setWidgets] = useState<WidgetPanel[]>([]);
  const [subscriptions, setSubscriptions] = useState<SubscriptionUsage[]>([]);
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [riskFilter, setRiskFilter] = useState<string>("all");
  const [searchQuery, setSearchQuery] = useState<string>("");
  const [liveRun, setLiveRun] = useState<{ id: string; title?: string } | null>(
    null
  );

  useEffect(() => {
    if (propRuns !== undefined) {
      setLocalRuns(propRuns);
      setLoadingRuns(false);
    }
  }, [propRuns]);

  useEffect(() => {
    if (propRuns !== undefined) {
      return;
    }
    let cancelled = false;
    setLoadingRuns(true);
    fetchRuns({ limit: 50 })
      .then((res) => {
        if (!cancelled) {
          setLocalRuns(res.runs ?? []);
          setRunsError(null);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setRunsError(
            err instanceof Error ? err.message : "Failed to load runs"
          );
        }
      })
      .finally(() => {
        if (!cancelled) {
          setLoadingRuns(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [propRuns, refreshTrigger]);

  useEffect(() => {
    let cancelled = false;
    fetchWidgets("7d")
      .then((res) => {
        if (!cancelled) {
          setWidgets(res.widgets ?? []);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setWidgets([]);
        }
      });
    fetchSubscriptionUsage()
      .then((res) => {
        if (!cancelled) {
          setSubscriptions(res.subscriptions ?? []);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setSubscriptions([]);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [refreshTrigger]);

  const waitingRuns = useMemo(
    () => localRuns.filter((r) => r.status === "waiting_human"),
    [localRuns]
  );

  const filteredRuns = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const matched = localRuns.filter((run) => {
      if (statusFilter !== "all" && run.status !== statusFilter) {
        return false;
      }
      if (riskFilter !== "all" && run.risk_level !== riskFilter) {
        return false;
      }
      if (!q) {
        return true;
      }
      return (
        run.id.toLowerCase().includes(q) ||
        run.issue_title.toLowerCase().includes(q) ||
        String(run.issue_number).includes(q) ||
        run.branch.toLowerCase().includes(q)
      );
    });
    // Pin runs waiting on the user to the top so they are immediately noticeable.
    return [...matched].sort((a, b) => {
      const aWait = a.status === "waiting_human" ? 0 : 1;
      const bWait = b.status === "waiting_human" ? 0 : 1;
      return aWait - bWait;
    });
  }, [localRuns, statusFilter, riskFilter, searchQuery]);

  const stats = useMemo(() => {
    const now = Date.now();
    const startOfToday = new Date();
    startOfToday.setHours(0, 0, 0, 0);
    const todayMs = startOfToday.getTime();
    const weekMs = now - 7 * 24 * 60 * 60 * 1000;

    let runsToday = 0;
    let mergedThisWeek = 0;
    let mergedTotal = 0;
    let failedTotal = 0;
    let heldTotal = 0;
    let activeCount = 0;
    let waitingCount = 0;
    let totalTokensIn = 0;
    let totalTokensOut = 0;
    let spendTodayUSD = 0;
    let spendWeekUSD = 0;
    let totalCostUSD = 0;

    const statusCounts: Record<string, number> = {};

    for (const run of localRuns) {
      statusCounts[run.status] = (statusCounts[run.status] ?? 0) + 1;
      const createdMs = Date.parse(run.created_at);
      const tokensIn = run.tokens_in ?? 0;
      const tokensOut = run.tokens_out ?? 0;
      const cost = run.estimated_cost_usd ?? 0;

      totalTokensIn += tokensIn;
      totalTokensOut += tokensOut;
      totalCostUSD += cost;

      if (!Number.isNaN(createdMs) && createdMs >= todayMs) {
        runsToday += 1;
        spendTodayUSD += cost;
      }
      if (!Number.isNaN(createdMs) && createdMs >= weekMs) {
        spendWeekUSD += cost;
        if (run.status === "merged" || run.status === "done") {
          mergedThisWeek += 1;
        }
      }

      if (run.status === "merged" || run.status === "done") {
        mergedTotal += 1;
      } else if (run.status === "failed") {
        failedTotal += 1;
      } else if (run.status === "held_for_human") {
        heldTotal += 1;
      } else if (run.status === "waiting_human") {
        waitingCount += 1;
      } else if (run.status === "running" || run.status === "queued") {
        activeCount += 1;
      }
    }

    const decided = mergedTotal + failedTotal;
    const successRate =
      decided > 0 ? `${Math.round((mergedTotal / decided) * 100)}%` : "—";

    return {
      runsToday,
      mergedThisWeek,
      mergedTotal,
      heldTotal,
      activeCount,
      waitingCount,
      successRate,
      decided,
      totalTokens: totalTokensIn + totalTokensOut,
      totalTokensIn,
      totalTokensOut,
      spendTodayUSD,
      spendWeekUSD,
      totalCostUSD,
      statusCounts,
    };
  }, [localRuns]);

  const chipsToRender = useMemo(() => {
    const base = [...STATUS_CHIPS];
    if ((stats.statusCounts["waiting_quota"] ?? 0) > 0) {
      base.splice(4, 0, { value: "waiting_quota", label: "Quota wait" });
    }
    return base;
  }, [stats.statusCounts]);

  return (
    <div className="space-y-6">
      {/* Screen 1 Summary Header: 4 KPI Cards */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
            Runs Today
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {stats.runsToday}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#A1A1AA]">
              {localRuns.length} tracked
            </span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            {stats.activeCount} active ·{" "}
            <span className={stats.waitingCount > 0 ? "text-[#B4F224]" : ""}>
              {stats.waitingCount} waiting
            </span>{" "}
            · {stats.heldTotal} held
          </div>
        </div>

        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
            Merged This Week
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#34D399]">
              {stats.mergedThisWeek}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
              last 7d
            </span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            {stats.mergedTotal} merged overall
          </div>
        </div>

        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
            Success Rate
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {stats.successRate}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
              {formatTokenCount(stats.totalTokens)} tokens
            </span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            {formatTokenCount(stats.totalTokensIn)} in /{" "}
            {formatTokenCount(stats.totalTokensOut)} out
          </div>
        </div>

        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          {subscriptions.length > 0 && stats.totalCostUSD <= 0 ? (
            (() => {
              const sub = subscriptions[0];
              const primary = sub.windows[0];
              const secondary = sub.windows[1];
              return (
                <>
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
                      Subscription Usage
                    </span>
                    <span className="font-mono text-[10px] text-[#A1A1AA]">
                      {sub.label}
                    </span>
                  </div>
                  {sub.error ? (
                    <div className="mt-1.5 text-xs text-[#FBBF24]">
                      {sub.error}
                    </div>
                  ) : primary ? (
                    (() => {
                      const remaining = Math.min(
                        100,
                        Math.max(0, Math.round(100 - primary.used_percent))
                      );
                      const secondaryRemaining = secondary
                        ? Math.min(
                            100,
                            Math.max(0, Math.round(100 - secondary.used_percent))
                          )
                        : null;
                      return (
                        <>
                          <div className="mt-1.5 flex items-baseline gap-2">
                            <span
                              className={`font-mono text-2xl font-semibold tabular-nums ${
                                sub.limit_reached || remaining <= 10
                                  ? "text-[#F87171]"
                                  : remaining <= 30
                                    ? "text-[#FBBF24]"
                                    : "text-[#B4F224]"
                              }`}
                            >
                              {remaining}% left
                            </span>
                            <span className="font-mono text-[11px] text-[#A1A1AA]">
                              {primary.label}
                            </span>
                          </div>
                          <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-[#26262A]">
                            <div
                              className={`h-full rounded-full transition-all ${
                                sub.limit_reached || remaining <= 10
                                  ? "bg-[#F87171]"
                                  : remaining <= 30
                                    ? "bg-[#FBBF24]"
                                    : "bg-[#B4F224]"
                              }`}
                              style={{
                                width: `${remaining}%`,
                              }}
                            />
                          </div>
                          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
                            {secondary && secondaryRemaining !== null
                              ? `${secondaryRemaining}% left ${secondary.label} · `
                              : ""}
                            resets in{" "}
                            {formatResetCountdown(primary.reset_after_seconds)}
                          </div>
                        </>
                      );
                    })()
                  ) : (
                    <div className="mt-1.5 font-mono text-sm text-[#A1A1AA]">
                      Connected
                    </div>
                  )}
                </>
              );
            })()
          ) : (
            <>
              <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
                Spend Today
              </div>
              <div className="mt-1.5 font-mono text-xl font-semibold tabular-nums text-[#EDEDED]">
                {formatCostUSD(stats.spendTodayUSD)}
              </div>
              <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
                Total: {formatCostUSD(stats.totalCostUSD)}
              </div>
            </>
          )}
        </div>
      </div>

      {/* Status Filter Chips + Search + Risk Filter + New Task */}
      <div className="space-y-3 rounded-xl border border-[#26262A] bg-[#131316] p-4">
        <div
          role="group"
          aria-label="Run status filter chips"
          className="flex flex-wrap items-center gap-1.5"
        >
          {chipsToRender.map((chip) => {
            const count =
              chip.value === "all"
                ? localRuns.length
                : stats.statusCounts[chip.value] ?? 0;
            const active = statusFilter === chip.value;
            const isAttentionChip = chip.value === "waiting_human";
            return (
              <button
                key={chip.value}
                type="button"
                aria-pressed={active}
                onClick={() => setStatusFilter(chip.value)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition-colors ${
                  active
                    ? isAttentionChip
                      ? "border-[#B4F224]/60 bg-[#B4F224]/15 text-[#B4F224]"
                      : "border-[#3F3F46] bg-[#18181B] text-[#EDEDED]"
                    : isAttentionChip && count > 0
                      ? "border-[#B4F224]/35 bg-[#B4F224]/[0.06] text-[#B4F224] hover:border-[#B4F224]/60"
                      : "border-[#26262A] bg-[#0E0E10] text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED]"
                }`}
              >
                {isAttentionChip && count > 0 && (
                  <span className="h-1.5 w-1.5 rounded-full bg-[#B4F224]" />
                )}
                <span>{chip.label}</span>
                <span className="font-mono text-[10px] tabular-nums text-[#71717A]">
                  {count}
                </span>
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <div className="relative min-w-[210px] flex-1">
            <Search className="pointer-events-none absolute left-3 top-2.5 h-3.5 w-3.5 text-[#71717A]" />
            <input
              type="search"
              aria-label="Search runs"
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              placeholder="Filter by issue #number, title, run ID, or branch..."
              className="w-full rounded-lg border border-[#26262A] bg-[#0E0E10] py-1.5 pl-8 pr-3 text-xs text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none"
            />
          </div>

          <div className="flex items-center gap-2">
            <label
              htmlFor="runs-risk-filter"
              className="text-xs font-medium text-[#71717A]"
            >
              Risk filter
            </label>
            <select
              id="runs-risk-filter"
              aria-label="Risk filter"
              value={riskFilter}
              onChange={(e) => setRiskFilter(e.target.value)}
              className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 font-mono text-xs text-[#EDEDED] focus:border-[#B4F224] focus:outline-none"
            >
              <option value="all">All risks</option>
              <option value="low">low</option>
              <option value="high">high</option>
            </select>
          </div>

          {onNewTask && (
            <button
              type="button"
              onClick={onNewTask}
              className="inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-3 py-1.5 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47]"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>New Task</span>
            </button>
          )}
        </div>
      </div>

      {runsError && (
        <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 px-4 py-3 text-xs text-[#F87171]">
          {runsError}
        </div>
      )}

      {waitingRuns.length > 0 && (
        <div
          role="status"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#B4F224]/45 bg-[#B4F224]/[0.08] px-4 py-3"
        >
          <div className="flex items-center gap-2.5">
            <span className="inline-flex h-2.5 w-2.5 shrink-0 rounded-full bg-[#B4F224] animate-pulse" />
            <div>
              <div className="text-xs font-semibold text-[#EDEDED]">
                {waitingRuns.length === 1
                  ? `1 run is waiting for your input (#${waitingRuns[0].issue_number})`
                  : `${waitingRuns.length} runs are waiting for your input`}
              </div>
              <div className="text-[11px] text-[#A1A1AA]">
                {waitingRuns[0].issue_title || waitingRuns[0].id}
              </div>
            </div>
          </div>
          <div className="flex items-center gap-2">
            {statusFilter !== "waiting_human" && (
              <button
                type="button"
                onClick={() => setStatusFilter("waiting_human")}
                className="rounded-lg border border-[#B4F224]/40 bg-[#0E0E10] px-2.5 py-1 text-xs font-medium text-[#B4F224] transition-colors hover:bg-[#B4F224]/15"
              >
                Show waiting ({waitingRuns.length})
              </button>
            )}
            <button
              type="button"
              onClick={() => onSelectRun(waitingRuns[0].id)}
              className="rounded-lg bg-[#B4F224] px-3 py-1 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47]"
            >
              Respond now →
            </button>
          </div>
        </div>
      )}

      {/* Runs Table / Mobile Cards */}
      <section className="overflow-hidden rounded-xl border border-[#26262A] bg-[#131316]">
        <div className="flex items-center justify-between border-b border-[#26262A] px-5 py-3">
          <h2 className="text-xs font-semibold uppercase tracking-wider text-[#A1A1AA]">
            Pipeline Queue &amp; History
          </h2>
          <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
            {filteredRuns.length} shown
          </span>
        </div>

        {/* Desktop Column Headers */}
        {!loadingRuns && filteredRuns.length > 0 && (
          <div className="hidden border-b border-[#26262A] bg-[#0E0E10] px-5 py-2 font-mono text-[10px] font-medium uppercase tracking-wider text-[#71717A] xl:grid xl:grid-cols-[136px_minmax(210px,1.8fr)_240px_145px_132px_72px_138px] xl:gap-3">
            <span>Status</span>
            <span>Issue &amp; Branch</span>
            <span>Pipeline</span>
            <span>Model · Policy</span>
            <span>Tokens · Cost</span>
            <span>Elapsed</span>
            <span className="text-right">Links</span>
          </div>
        )}

        {loadingRuns ? (
          <div className="p-6 font-mono text-xs text-[#71717A]">
            Loading runs...
          </div>
        ) : localRuns.length === 0 ? (
          <div className="flex flex-col items-center justify-center px-6 py-12 text-center">
            <div className="flex h-10 w-10 items-center justify-center rounded-xl border border-[#26262A] bg-[#0E0E10] text-[#71717A]">
              <Inbox className="h-5 w-5" />
            </div>
            <h3 className="mt-3 text-sm font-semibold text-[#EDEDED]">
              No runs yet
            </h3>
            <p className="mt-1 max-w-md text-xs leading-relaxed text-[#A1A1AA]">
              Label a GitHub issue with <code className="rounded border border-[#26262A] bg-[#0E0E10] px-1.5 py-0.5 font-mono text-[11px] text-[#EDEDED]">factory</code> to start your first run, or trigger one directly from the control plane.
            </p>
            {onNewTask && (
              <button
                type="button"
                onClick={onNewTask}
                className="mt-4 inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-3.5 py-2 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47]"
              >
                <Plus className="h-3.5 w-3.5" />
                <span>Submit Task</span>
              </button>
            )}
          </div>
        ) : filteredRuns.length === 0 ? (
          <div className="flex flex-col items-center justify-center gap-2.5 p-8 text-center text-xs text-[#71717A]">
            <p>No runs match the selected filters.</p>
            <button
              type="button"
              onClick={() => {
                setStatusFilter("all");
                setRiskFilter("all");
                setSearchQuery("");
              }}
              className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 text-xs text-[#EDEDED] hover:border-[#3F3F46]"
            >
              Reset filters
            </button>
          </div>
        ) : (
          <div className="divide-y divide-[#26262A]">
            {filteredRuns.map((run) => {
              const safeIssueUrl = sanitizeExternalUrl(run.issue_url);
              const safePrUrl = sanitizeExternalUrl(run.pr_url);
              const mergeInfo = autoMergeStatus(run);
              const isHighRisk = run.risk_level === "high";
              const isWaitingHuman = run.status === "waiting_human";
              const riskTooltip =
                run.risk_reasons && run.risk_reasons.length > 0
                  ? run.risk_reasons.join("; ")
                  : isHighRisk
                    ? "High risk"
                    : "Low risk";
              const totalRunTokens =
                (run.tokens_in ?? 0) + (run.tokens_out ?? 0);
              const activeModel = resolveRunModel(run, crew);

              return (
                <div
                  key={run.id}
                  role="button"
                  tabIndex={0}
                  onClick={() => onSelectRun(run.id)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      onSelectRun(run.id);
                    }
                  }}
                  className={`grid grid-cols-1 gap-3 px-4 py-3.5 text-left transition-colors focus:outline-none sm:px-5 xl:grid-cols-[136px_minmax(210px,1.8fr)_240px_145px_132px_72px_138px] xl:items-center xl:gap-3 ${
                    isWaitingHuman
                      ? "border-l-2 border-l-[#B4F224] bg-[#B4F224]/[0.05] hover:bg-[#B4F224]/[0.09] focus:bg-[#B4F224]/[0.09]"
                      : "hover:bg-[#18181B] focus:bg-[#18181B]"
                  }`}
                >
                  {/* Column 1: Status */}
                  <div className="flex flex-wrap items-center justify-between gap-2 xl:block xl:space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <StatusPill status={run.status} />
                      {isWaitingHuman && (
                        <span className="inline-flex items-center gap-1 rounded border border-[#B4F224]/50 bg-[#B4F224]/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide text-[#B4F224]">
                          <span className="h-1.5 w-1.5 rounded-full bg-[#B4F224] animate-pulse" />
                          Action needed
                        </span>
                      )}
                      {run.status === "running" && (
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation();
                            setLiveRun({
                              id: run.id,
                              title:
                                run.issue_title || `Issue #${run.issue_number}`,
                            });
                          }}
                          className="inline-flex items-center gap-1 rounded border border-[#4ADE80]/40 bg-[#4ADE80]/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-[#4ADE80] transition-colors hover:bg-[#4ADE80]/20"
                        >
                          <Activity className="h-2.5 w-2.5" />
                          <span>Watch Live</span>
                        </button>
                      )}
                    </div>
                    <div className="font-mono text-[10px] text-[#71717A] xl:block">
                      {run.id}
                    </div>
                  </div>

                  {/* Column 2: Issue # + Title + Branch + Risk reasons */}
                  <div className="min-w-0 space-y-1">
                    <div className="flex items-baseline gap-2">
                      <span className="shrink-0 font-mono text-xs tabular-nums text-[#71717A]">
                        #{run.issue_number}
                      </span>
                      <span className="truncate text-sm font-medium text-[#EDEDED]">
                        {run.issue_title || `Issue #${run.issue_number}`}
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-2 text-xs text-[#71717A]">
                      <span className="inline-flex items-center gap-1 truncate font-mono text-[11px] text-[#A1A1AA]">
                        <GitBranch className="h-3 w-3 shrink-0 text-[#52525B]" />
                        {run.branch}
                      </span>
                      <span className="font-mono text-[10px] tabular-nums text-[#52525B]">
                        T{run.current_tier} · #{run.attempt_count}
                      </span>
                      {run.sandbox_mode && (
                        <span
                          className="rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 font-mono text-[10px] text-[#A1A1AA]"
                          title={`Executed in ${run.sandbox_mode} mode`}
                        >
                          {run.sandbox_mode}
                        </span>
                      )}
                    </div>
                    {run.risk_reasons && run.risk_reasons.length > 0 && (
                      <div className="flex flex-wrap gap-1 pt-0.5">
                        {run.risk_reasons.map((reason, idx) => (
                          <span
                            key={idx}
                            className="rounded border border-[#FBBF24]/25 bg-[#FBBF24]/10 px-1.5 py-0.5 font-mono text-[10px] text-[#FBBF24]"
                          >
                            {reason}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  {/* Column 3: 5-Stage Pipeline Progress */}
                  <div className="min-w-0">
                    <PipelineProgress
                      currentStep={run.current_step}
                      runStatus={run.status}
                      variant="compact"
                    />
                  </div>

                  {/* Column 4: Model, Risk & Auto-merge */}
                  <div className="flex flex-wrap items-center gap-1.5 xl:flex-col xl:items-start xl:gap-1">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate font-mono text-[11px] text-[#A1A1AA]">
                        {activeModel ?? `Tier ${run.current_tier}`}
                      </span>
                      <span
                        title={riskTooltip}
                        className={`inline-flex items-center gap-1 rounded-full border px-1.5 py-0.5 font-mono text-[10px] ${
                          isHighRisk
                            ? "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
                            : "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                        }`}
                      >
                        {isHighRisk ? (
                          <ShieldAlert className="h-2.5 w-2.5" />
                        ) : (
                          <ShieldCheck className="h-2.5 w-2.5" />
                        )}
                        <span>{run.risk_level || "low"}</span>
                      </span>
                    </div>
                    <span
                      className={`inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${mergeInfo.classes}`}
                    >
                      {mergeInfo.label}
                    </span>
                  </div>

                  {/* Column 5: Tokens & Cost */}
                  <div className="flex items-baseline gap-3 font-mono text-xs tabular-nums xl:block xl:space-y-0.5">
                    <div className="text-[#EDEDED]">
                      {totalRunTokens > 0
                        ? formatTokenCount(totalRunTokens)
                        : "—"}
                    </div>
                    <div className="text-[11px] text-[#71717A]">
                      {formatCostOrSubscription(
                        run.estimated_cost_usd ?? 0,
                        subscriptions
                      )}
                    </div>
                  </div>

                  {/* Column 6: Elapsed */}
                  <div className="font-mono text-xs tabular-nums text-[#A1A1AA]">
                    {formatDuration(run.created_at, run.finished_at)}
                  </div>

                  {/* Column 7: Issue & PR Links */}
                  <div className="flex flex-wrap items-center gap-1.5 xl:justify-end">
                    {safeIssueUrl && (
                      <a
                        href={safeIssueUrl}
                        target="_blank"
                        rel="noopener noreferrer"
                        onClick={(e) => e.stopPropagation()}
                        className="inline-flex items-center gap-1 rounded-md border border-[#26262A] bg-[#0E0E10] px-2 py-1 font-mono text-[11px] tabular-nums text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
                      >
                        <span>#{run.issue_number}</span>
                        <ExternalLink className="h-3 w-3" />
                      </a>
                    )}
                    {safePrUrl && (
                      <a
                        href={safePrUrl}
                        target="_blank"
                        rel="noopener noreferrer"
                        onClick={(e) => e.stopPropagation()}
                        className="inline-flex items-center gap-1 rounded-md border border-[#38BDF8]/30 bg-[#38BDF8]/10 px-2 py-1 font-mono text-[11px] tabular-nums text-[#38BDF8] transition-colors hover:bg-[#38BDF8]/20"
                      >
                        <GitPullRequest className="h-3 w-3" />
                        <span>
                          {run.pr_number ? `PR #${run.pr_number}` : "PR"}
                        </span>
                        <ExternalLink className="h-3 w-3" />
                      </a>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Declarative Plugin Widgets */}
      {widgets.length > 0 && (
        <section aria-label="Plugin widgets" className="space-y-3">
          <div className="flex items-center gap-2 font-mono text-[11px] font-semibold uppercase tracking-wider text-[#71717A]">
            <Sparkles className="h-3.5 w-3.5 text-[#A1A1AA]" />
            <span>Plugin Widgets</span>
          </div>
          <div className="grid gap-4 md:grid-cols-2">
            {widgets.map((panel) => (
              <div
                key={panel.plugin}
                className="rounded-xl border border-[#26262A] bg-[#131316] p-4"
              >
                <div className="mb-3 flex items-center justify-between gap-2 border-b border-[#26262A] pb-2">
                  <h3 className="text-sm font-semibold text-[#EDEDED]">
                    {panel.title || panel.plugin}
                  </h3>
                  <span className="rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[10px] text-[#71717A]">
                    {panel.plugin}
                  </span>
                </div>
                <DeclarativeWidgetBody panel={panel} />
              </div>
            ))}
          </div>
        </section>
      )}

      {liveRun && (
        <LiveAgentDrawer
          runId={liveRun.id}
          issueTitle={liveRun.title}
          onClose={() => setLiveRun(null)}
        />
      )}
    </div>
  );
}

export default RunsPage;
