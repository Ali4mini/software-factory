import { useCallback, useEffect, useState } from "react";
import { ExternalLink, History, Play, Search } from "lucide-react";
import {
  APIError,
  Principal,
  RetroStatusResponse,
  RetroSummary,
  fetchMe,
  fetchRetro,
  triggerRetro,
} from "../api/client";
import { formatTimestamp, sanitizeExternalUrl } from "../utils/format";

export interface RetroPageProps {
  principal?: Principal | null;
}

export function RetroPage({ principal: propPrincipal }: RetroPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [status, setStatus] = useState<RetroStatusResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [triggerBusy, setTriggerBusy] = useState(false);
  const [triggerError, setTriggerError] = useState<string | null>(null);
  const [lastSummary, setLastSummary] = useState<RetroSummary | null>(null);

  useEffect(() => {
    if (propPrincipal !== undefined) {
      setResolvedPrincipal(propPrincipal);
      return;
    }
    let cancelled = false;
    fetchMe()
      .then((me) => {
        if (!cancelled) {
          setResolvedPrincipal(me);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setResolvedPrincipal(null);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [propPrincipal]);

  const loadRetro = useCallback(async () => {
    try {
      const res = await fetchRetro();
      setStatus(res);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load retro status");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    setLoading(true);
    void loadRetro();
  }, [loadRetro]);

  const isOperator = resolvedPrincipal?.role === "operator";

  const handleTrigger = async (mode: "apply" | "scan") => {
    if (!isOperator) {
      return;
    }
    setTriggerBusy(true);
    setTriggerError(null);
    try {
      const summary = await triggerRetro(mode);
      setLastSummary(summary);
      await loadRetro();
    } catch (err) {
      setTriggerError(
        err instanceof APIError ? err.message : "Failed to trigger retro run"
      );
    } finally {
      setTriggerBusy(false);
    }
  };

  if (loading) {
    return (
      <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-6 text-sm text-slate-400">
        Loading retro status...
      </div>
    );
  }

  if (error || !status) {
    return (
      <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm text-rose-200">
        {error || "Retro state unavailable."}
      </div>
    );
  }

  const capTotal = Math.max(status.max_prs_per_week, 0);
  const capUsed = Math.max(status.prs_used_last_7d, 0);
  const capPct = capTotal > 0 ? Math.min(100, Math.round((capUsed / capTotal) * 100)) : 0;

  return (
    <div className="space-y-6">
      {/* Schedule, Core Repo & Weekly PR Cap */}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Retro Schedule
          </div>
          <div className="mt-2 flex items-center gap-2">
            <span
              className={`rounded-full border px-2.5 py-0.5 text-xs font-medium ${
                status.enabled
                  ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
                  : "border-slate-700 bg-slate-800 text-slate-300"
              }`}
            >
              {status.enabled ? "Enabled" : "Disabled"}
            </span>
            {status.running && (
              <span className="rounded-full border border-cyan-500/40 bg-cyan-500/10 px-2.5 py-0.5 text-xs font-medium text-cyan-300">
                Running
              </span>
            )}
          </div>
          <dl className="mt-3 space-y-1 text-xs">
            <div className="flex justify-between">
              <dt className="text-slate-400">scan_cron</dt>
              <dd className="font-mono text-slate-200">{status.scan_cron || "—"}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-slate-400">pr_cron</dt>
              <dd className="font-mono text-slate-200">{status.pr_cron || "—"}</dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-slate-400">core_repo</dt>
              <dd className="font-mono text-cyan-300">{status.core_repo || "—"}</dd>
            </div>
          </dl>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Weekly PR Cap (7d)
          </div>
          <div className="mt-2 flex items-baseline justify-between">
            <span className="font-mono text-2xl font-semibold text-slate-100">
              {capUsed} / {capTotal}
            </span>
            <span className="font-mono text-xs text-emerald-300">
              {status.cap_remaining} remaining
            </span>
          </div>
          <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              className="h-full rounded-full bg-cyan-500 transition-all"
              style={{ width: `${capPct}%` }}
            />
          </div>
          <p className="mt-2 text-xs text-slate-400">
            Excess proposals are automatically downgraded to GitHub issues when the weekly cap is reached.
          </p>
        </div>

        {/* Manual Trigger Controls (Operator-only) */}
        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Manual Trigger
          </div>
          <p className="mt-1.5 text-xs text-slate-400">
            Run pattern clustering immediately as{" "}
            <span className="font-mono text-slate-200">
              {resolvedPrincipal?.actor_id ?? "operator"}
            </span>
            .
          </p>
          <div className="mt-4 flex flex-wrap gap-2">
            <button
              type="button"
              disabled={!isOperator || triggerBusy || status.running}
              onClick={() => void handleTrigger("apply")}
              className="inline-flex items-center gap-1.5 rounded-lg bg-cyan-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-cyan-500 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <Play className="h-3.5 w-3.5" />
              <span>Trigger Retro (Apply)</span>
            </button>
            <button
              type="button"
              disabled={!isOperator || triggerBusy || status.running}
              onClick={() => void handleTrigger("scan")}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2 text-xs font-medium text-slate-200 hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <Search className="h-3.5 w-3.5" />
              <span>Scan Only</span>
            </button>
          </div>
          {!isOperator && (
            <p className="mt-2 text-[11px] text-amber-300">
              Operator role required to trigger retro runs.
            </p>
          )}
          {triggerError && (
            <div className="mt-3 rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 text-xs text-rose-200">
              {triggerError}
            </div>
          )}
        </div>
      </div>

      {/* Latest Trigger Summary */}
      {lastSummary && (
        <section className="rounded-xl border border-cyan-500/30 bg-cyan-500/10 p-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-cyan-100">
              Retro Run Completed: <span className="font-mono">{lastSummary.run_id}</span>
            </h3>
            <span className="rounded bg-slate-900/80 px-2 py-0.5 font-mono text-xs text-cyan-300">
              mode={lastSummary.mode} · actor={lastSummary.trigger_actor}
            </span>
          </div>
          <div className="mt-3 grid gap-2 sm:grid-cols-3 lg:grid-cols-6 text-xs">
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">Clusters Found</div>
              <div className="font-mono text-base font-semibold text-slate-100">
                {lastSummary.clusters_found}
              </div>
            </div>
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">PRs Opened</div>
              <div className="font-mono text-base font-semibold text-emerald-300">
                {lastSummary.prs_opened}
              </div>
            </div>
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">Project Issues</div>
              <div className="font-mono text-base font-semibold text-cyan-300">
                {lastSummary.project_issues_filed}
              </div>
            </div>
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">Core Issues</div>
              <div className="font-mono text-base font-semibold text-amber-300">
                {lastSummary.core_issues_filed}
              </div>
            </div>
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">Downgraded</div>
              <div className="font-mono text-base font-semibold text-slate-200">
                {lastSummary.downgraded_to_issue}
              </div>
            </div>
            <div className="rounded bg-slate-950/70 p-2.5">
              <div className="text-slate-400">Skipped Dupes</div>
              <div className="font-mono text-base font-semibold text-slate-400">
                {lastSummary.skipped_duplicates}
              </div>
            </div>
          </div>
        </section>
      )}

      {/* Historical Retro Actions Table */}
      <section className="overflow-hidden rounded-xl border border-slate-800/90 bg-slate-900/50">
        <div className="flex items-center gap-2 border-b border-slate-800/80 px-5 py-3.5">
          <History className="h-4 w-4 text-cyan-400" />
          <h3 className="text-sm font-semibold text-slate-100">
            Retro Actions History
          </h3>
        </div>

        {(status.actions ?? []).length === 0 ? (
          <div className="p-8 text-center text-sm text-slate-400">
            No retro actions recorded yet.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-slate-800 text-slate-400">
                  <th className="px-5 py-2.5 font-medium">Action Type</th>
                  <th className="px-4 py-2.5 font-medium">Pattern Hash</th>
                  <th className="px-4 py-2.5 font-medium">Occurrences</th>
                  <th className="px-4 py-2.5 font-medium">Target</th>
                  <th className="px-5 py-2.5 font-medium">Created</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/70">
                {status.actions.map((action) => {
                  const safeUrl = sanitizeExternalUrl(action.target_url);
                  return (
                    <tr key={action.id} className="text-slate-200">
                      <td className="px-5 py-3">
                        <span
                          className={`inline-flex rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-medium ${
                            action.action_type === "project_pr"
                              ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
                              : action.action_type === "core_issue"
                                ? "border-amber-500/40 bg-amber-500/10 text-amber-300"
                                : "border-cyan-500/40 bg-cyan-500/10 text-cyan-300"
                          }`}
                        >
                          {action.action_type}
                        </span>
                      </td>
                      <td className="px-4 py-3 font-mono text-slate-300">
                        {action.pattern_hash}
                      </td>
                      <td className="px-4 py-3 font-mono text-slate-200">
                        {action.occurrences}
                      </td>
                      <td className="px-4 py-3">
                        {safeUrl ? (
                          <a
                            href={safeUrl}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="inline-flex items-center gap-1 font-mono text-cyan-300 hover:underline"
                          >
                            <span>{safeUrl}</span>
                            <ExternalLink className="h-3 w-3 shrink-0" />
                          </a>
                        ) : (
                          <span className="font-mono text-slate-400">
                            {action.target_url || "—"}
                          </span>
                        )}
                      </td>
                      <td className="px-5 py-3 font-mono text-slate-400">
                        {formatTimestamp(action.created_at)}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}

export default RetroPage;
