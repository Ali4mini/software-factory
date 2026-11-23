import { useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  ExternalLink,
  GitBranch,
  GitPullRequest,
  Search,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import {
  Run,
  WidgetPanel,
  fetchRuns,
  fetchWidgets,
} from "../api/client";
import {
  autoMergeStatus,
  formatCostUSD,
  formatDuration,
  formatTokenCount,
  runStatusBadgeClasses,
  sanitizeExternalUrl,
} from "../utils/format";

export interface RunsPageProps {
  runs?: Run[];
  onSelectRun: (runId: string) => void;
  refreshTrigger?: number;
}

const RUN_STATUS_OPTIONS = [
  "all",
  "queued",
  "running",
  "waiting_human",
  "waiting_quota",
  "preempted",
  "merged",
  "held_for_human",
  "failed",
  "cancelled",
];

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function renderCellValue(value: unknown): string {
  if (value === null || value === undefined) {
    return "—";
  }
  if (typeof value === "string" || typeof value === "number" || typeof value === "boolean") {
    return String(value);
  }
  return JSON.stringify(value);
}

function DeclarativeWidgetBody({ panel }: { panel: WidgetPanel }) {
  if (panel.error) {
    return (
      <div className="flex items-start gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 p-3 text-xs text-rose-200">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-rose-400" />
        <span>{panel.error}</span>
      </div>
    );
  }

  const { kind, data } = panel;

  // Table rendering: { columns?: string[], rows: ... } or array of records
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
              <tr className="border-b border-slate-800 text-slate-400">
                {columns.map((col) => (
                  <th key={col} className="px-2 py-1.5 font-medium">
                    {col}
                  </th>
                ))}
              </tr>
            </thead>
          )}
          <tbody className="divide-y divide-slate-800/60">
            {rows.map((row, idx) => {
              const cells = Array.isArray(row)
                ? row
                : isRecord(row)
                  ? columns.map((c) => row[c])
                  : [row];
              return (
                <tr key={idx} className="text-slate-200">
                  {cells.map((cell, cIdx) => (
                    <td key={cIdx} className="px-2 py-1.5 font-mono">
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

  // List rendering
  if (
    (kind === "list" || Array.isArray(data)) &&
    (Array.isArray(data) || (isRecord(data) && Array.isArray(data.items)))
  ) {
    const items = Array.isArray(data) ? data : (data.items as unknown[]);
    return (
      <ul className="space-y-1.5 text-xs text-slate-200">
        {items.map((item, idx) => (
          <li
            key={idx}
            className="flex items-center justify-between rounded border border-slate-800 bg-slate-950/60 px-2.5 py-1.5"
          >
            {isRecord(item) ? (
              <>
                <span className="font-medium text-slate-200">
                  {renderCellValue(item.label ?? item.name ?? item.title ?? idx)}
                </span>
                <span className="font-mono text-slate-400">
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

  // Status badges or Key-Value stat cards
  if (isRecord(data)) {
    const entries = Object.entries(data);
    if (entries.length === 0) {
      return <p className="text-xs text-slate-500">No metrics reported.</p>;
    }
    if (kind === "status" || kind === "badges") {
      return (
        <div className="flex flex-wrap gap-2">
          {entries.map(([key, val]) => (
            <span
              key={key}
              className="inline-flex items-center gap-1.5 rounded-full border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs"
            >
              <span className="text-slate-400">{key}:</span>
              <span className="font-mono font-medium text-cyan-300">
                {renderCellValue(val)}
              </span>
            </span>
          ))}
        </div>
      );
    }
    return (
      <div className="grid gap-2.5 sm:grid-cols-2">
        {entries.map(([key, val]) => (
          <div
            key={key}
            className="rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2"
          >
            <div className="truncate font-mono text-[11px] uppercase tracking-wider text-slate-400">
              {key.replace(/_/g, " ")}
            </div>
            <div className="mt-1 font-mono text-base font-semibold text-slate-100">
              {renderCellValue(val)}
            </div>
          </div>
        ))}
      </div>
    );
  }

  if (data === undefined || data === null) {
    return <p className="text-xs text-slate-500">No data available.</p>;
  }

  return (
    <pre className="overflow-x-auto rounded bg-slate-950 p-2 font-mono text-xs text-slate-300">
      {renderCellValue(data)}
    </pre>
  );
}

export function RunsPage({ runs: propRuns, onSelectRun, refreshTrigger }: RunsPageProps) {
  const [localRuns, setLocalRuns] = useState<Run[]>(propRuns ?? []);
  const [loadingRuns, setLoadingRuns] = useState<boolean>(propRuns === undefined);
  const [runsError, setRunsError] = useState<string | null>(null);

  const [widgets, setWidgets] = useState<WidgetPanel[]>([]);
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [riskFilter, setRiskFilter] = useState<string>("all");
  const [searchQuery, setSearchQuery] = useState<string>("");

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
          setRunsError(err instanceof Error ? err.message : "Failed to load runs");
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
    return () => {
      cancelled = true;
    };
  }, [refreshTrigger]);

  const filteredRuns = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return localRuns.filter((run) => {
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
  }, [localRuns, statusFilter, riskFilter, searchQuery]);

  const usageStats = useMemo(() => {
    let totalTokensIn = 0;
    let totalTokensOut = 0;
    let totalCostUSD = 0;
    let activeCount = 0;
    let waitingCount = 0;
    let heldCount = 0;
    for (const run of localRuns) {
      totalTokensIn += run.tokens_in ?? 0;
      totalTokensOut += run.tokens_out ?? 0;
      totalCostUSD += run.estimated_cost_usd ?? 0;
      if (run.status === "running" || run.status === "queued") {
        activeCount += 1;
      }
      if (run.status === "waiting_human") {
        waitingCount += 1;
      }
      if (run.status === "held_for_human") {
        heldCount += 1;
      }
    }
    return {
      totalTokens: totalTokensIn + totalTokensOut,
      totalTokensIn,
      totalTokensOut,
      totalCostUSD,
      activeCount,
      waitingCount,
      heldCount,
    };
  }, [localRuns]);

  return (
    <div className="space-y-6">
      {/* Subscription-Safe Usage & Cost Summary Strip */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <div className="rounded-xl border border-slate-800/90 bg-slate-900/60 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Tracked Runs
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold text-slate-100">
              {localRuns.length}
            </span>
            <span className="text-xs text-slate-400">
              {usageStats.activeCount} active · {usageStats.waitingCount} waiting ·{" "}
              {usageStats.heldCount} held
            </span>
          </div>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/60 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Total Token Usage
          </div>
          <div className="mt-1.5 font-mono text-2xl font-semibold text-cyan-300">
            {formatTokenCount(usageStats.totalTokens)}
          </div>
          <div className="mt-0.5 font-mono text-[11px] text-slate-400">
            {formatTokenCount(usageStats.totalTokensIn)} in /{" "}
            {formatTokenCount(usageStats.totalTokensOut)} out
          </div>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/60 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Estimated API Spend
          </div>
          <div className="mt-1.5 font-mono text-xl font-semibold text-slate-100">
            {formatCostUSD(usageStats.totalCostUSD)}
          </div>
          <div className="mt-0.5 text-[11px] text-slate-400">
            OAuth subscription runs report N/A
          </div>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/60 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Filtered View
          </div>
          <div className="mt-1.5 font-mono text-2xl font-semibold text-emerald-300">
            {filteredRuns.length}
          </div>
          <div className="mt-0.5 text-[11px] text-slate-400">
            Matching current filters
          </div>
        </div>
      </div>

      {/* Filter Bar */}
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-800/90 bg-slate-900/50 p-4">
        <div className="relative min-w-[220px] flex-1">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-500" />
          <input
            type="search"
            aria-label="Search runs"
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
            placeholder="Search by issue title, #number, run ID, or branch..."
            className="w-full rounded-lg border border-slate-700 bg-slate-950 py-1.5 pl-9 pr-3 text-sm text-slate-100 placeholder:text-slate-500 focus:border-cyan-500 focus:outline-none"
          />
        </div>

        <div className="flex items-center gap-2">
          <label
            htmlFor="runs-status-filter"
            className="text-xs font-medium text-slate-400"
          >
            Status filter
          </label>
          <select
            id="runs-status-filter"
            aria-label="Status filter"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value)}
            className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 focus:border-cyan-500 focus:outline-none"
          >
            {RUN_STATUS_OPTIONS.map((opt) => (
              <option key={opt} value={opt}>
                {opt === "all" ? "All statuses" : opt}
              </option>
            ))}
          </select>
        </div>

        <div className="flex items-center gap-2">
          <label
            htmlFor="runs-risk-filter"
            className="text-xs font-medium text-slate-400"
          >
            Risk filter
          </label>
          <select
            id="runs-risk-filter"
            aria-label="Risk filter"
            value={riskFilter}
            onChange={(e) => setRiskFilter(e.target.value)}
            className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 focus:border-cyan-500 focus:outline-none"
          >
            <option value="all">All risks</option>
            <option value="low">low</option>
            <option value="high">high</option>
          </select>
        </div>
      </div>

      {runsError && (
        <div className="rounded-lg border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-sm text-rose-200">
          {runsError}
        </div>
      )}

      {/* Runs Table */}
      <section className="overflow-hidden rounded-xl border border-slate-800/90 bg-slate-900/50">
        <div className="border-b border-slate-800/80 px-5 py-3.5">
          <h2 className="text-sm font-semibold text-slate-100">Runs Queue & History</h2>
        </div>

        {loadingRuns ? (
          <div className="p-6 text-sm text-slate-400">Loading runs...</div>
        ) : filteredRuns.length === 0 ? (
          <div className="p-8 text-center text-sm text-slate-400">
            No runs match the selected filters.
          </div>
        ) : (
          <div className="divide-y divide-slate-800/70">
            {filteredRuns.map((run) => {
              const safeIssueUrl = sanitizeExternalUrl(run.issue_url);
              const safePrUrl = sanitizeExternalUrl(run.pr_url);
              const mergeInfo = autoMergeStatus(run);
              const isHighRisk = run.risk_level === "high";
              const riskTooltip =
                run.risk_reasons && run.risk_reasons.length > 0
                  ? run.risk_reasons.join("; ")
                  : isHighRisk
                    ? "High risk"
                    : "Low risk";
              const totalRunTokens = (run.tokens_in ?? 0) + (run.tokens_out ?? 0);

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
                  className="flex flex-col gap-3 px-5 py-4 text-left transition-colors hover:bg-slate-800/40 focus:bg-slate-800/40 focus:outline-none lg:flex-row lg:items-center lg:justify-between"
                >
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={`inline-flex items-center rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-medium ${runStatusBadgeClasses(run.status)}`}
                      >
                        {run.status}
                      </span>

                      <span className="truncate text-sm font-semibold text-slate-100">
                        {run.issue_title || `Issue #${run.issue_number}`}
                      </span>

                      <span className="font-mono text-xs text-slate-500">
                        {run.id}
                      </span>
                    </div>

                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-slate-400">
                      <span className="inline-flex items-center gap-1 font-mono">
                        <GitBranch className="h-3.5 w-3.5 text-slate-500" />
                        {run.branch}
                      </span>
                      <span className="font-mono">
                        step: <strong className="text-slate-200">{run.current_step}</strong> · tier{" "}
                        {run.current_tier} · attempts {run.attempt_count}
                      </span>
                      <span className="font-mono">
                        elapsed: {formatDuration(run.created_at, run.finished_at)}
                      </span>
                      <span className="font-mono">
                        tokens:{" "}
                        {totalRunTokens > 0 ? formatTokenCount(totalRunTokens) : "—"}
                      </span>
                      <span className="font-mono text-slate-300">
                        {formatCostUSD(run.estimated_cost_usd ?? 0)}
                      </span>
                    </div>

                    {run.risk_reasons && run.risk_reasons.length > 0 && (
                      <div className="flex flex-wrap gap-1.5 pt-0.5">
                        {run.risk_reasons.map((reason, idx) => (
                          <span
                            key={idx}
                            className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[11px] text-amber-200"
                          >
                            {reason}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-2 shrink-0">
                    {/* Risk Badge */}
                    <span
                      title={riskTooltip}
                      className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-1 text-xs font-medium ${
                        isHighRisk
                          ? "border-rose-500/40 bg-rose-500/10 text-rose-300"
                          : "border-emerald-500/30 bg-emerald-500/10 text-emerald-300"
                      }`}
                    >
                      {isHighRisk ? (
                        <ShieldAlert className="h-3.5 w-3.5" />
                      ) : (
                        <ShieldCheck className="h-3.5 w-3.5" />
                      )}
                      <span>Risk: {run.risk_level || "low"}</span>
                    </span>

                    {/* Auto-merge indicator */}
                    <span
                      className={`inline-flex items-center rounded-full border px-2.5 py-1 text-xs font-medium ${mergeInfo.classes}`}
                    >
                      {mergeInfo.label}
                    </span>

                    {/* Direct GitHub Issue & PR links */}
                    {safeIssueUrl && (
                      <a
                        href={safeIssueUrl}
                        target="_blank"
                        rel="noopener noreferrer"
                        onClick={(e) => e.stopPropagation()}
                        className="inline-flex items-center gap-1 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 font-mono text-xs text-slate-200 hover:border-cyan-500/50 hover:text-cyan-300"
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
                        className="inline-flex items-center gap-1 rounded-lg border border-cyan-500/40 bg-cyan-500/10 px-2.5 py-1 font-mono text-xs text-cyan-200 hover:bg-cyan-500/20"
                      >
                        <GitPullRequest className="h-3.5 w-3.5" />
                        <span>{run.pr_number ? `PR #${run.pr_number}` : "PR"}</span>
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
          <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-slate-400">
            <Sparkles className="h-3.5 w-3.5 text-cyan-400" />
            <span>Plugin Widgets</span>
          </div>
          <div className="grid gap-4 md:grid-cols-2">
            {widgets.map((panel) => (
              <div
                key={panel.plugin}
                className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-4"
              >
                <div className="mb-3 flex items-center justify-between gap-2 border-b border-slate-800/80 pb-2">
                  <h3 className="text-sm font-semibold text-slate-100">
                    {panel.title || panel.plugin}
                  </h3>
                  <span className="rounded bg-slate-800 px-2 py-0.5 font-mono text-[10px] text-slate-300">
                    {panel.plugin}
                  </span>
                </div>
                <DeclarativeWidgetBody panel={panel} />
              </div>
            ))}
          </div>
        </section>
      )}
    </div>
  );
}

export default RunsPage;
