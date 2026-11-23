import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Download,
  ExternalLink,
  History,
  Play,
  Search,
  Terminal,
} from "lucide-react";
import {
  APIError,
  Principal,
  RawAgentOutput,
  RetroStatusResponse,
  RetroSummary,
  fetchMe,
  fetchRetro,
  fetchRunArtifact,
  triggerRetro,
} from "../api/client";
import { formatTimestamp, sanitizeExternalUrl } from "../utils/format";
import {
  downloadArtifactAuthenticated,
  parseRawOutputContent,
} from "../utils/rawOutput";

export interface RetroPageProps {
  principal?: Principal | null;
}

interface RawOutputCacheEntry {
  loading: boolean;
  error: string | null;
  parsed: RawAgentOutput | null;
  rawText: string | null;
}

interface TriggerFailureInfo {
  message: string;
  runId?: string;
  rawOutputArtifactId?: string;
}

function extractFailureDetails(err: unknown): TriggerFailureInfo {
  if (!(err instanceof APIError)) {
    return {
      message:
        err instanceof Error ? err.message : "Failed to trigger retro run",
    };
  }
  const details =
    err.details && typeof err.details === "object"
      ? (err.details as Record<string, unknown>)
      : null;
  const runId =
    details && typeof details.run_id === "string" && details.run_id.trim() !== ""
      ? details.run_id.trim()
      : details &&
          typeof details.retro_run_id === "string" &&
          details.retro_run_id.trim() !== ""
        ? details.retro_run_id.trim()
        : undefined;
  const rawOutputArtifactId =
    details &&
    typeof details.raw_output_artifact_id === "string" &&
    details.raw_output_artifact_id.trim() !== ""
      ? details.raw_output_artifact_id.trim()
      : undefined;
  return {
    message: err.message,
    runId,
    rawOutputArtifactId,
  };
}

function RetroRawOutputPanel({
  runId,
  artifactId,
  entry,
  downloading,
  onDownload,
}: {
  runId: string;
  artifactId: string;
  entry?: RawOutputCacheEntry;
  downloading: boolean;
  onDownload: () => void;
}) {
  const parsed = entry?.parsed ?? null;

  return (
    <div
      data-testid={`retro-raw-output-${artifactId}`}
      className="space-y-2.5 rounded-lg border border-slate-800 bg-slate-950 p-3 text-xs"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-2">
        <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
          <span className="inline-flex items-center gap-1 text-slate-300">
            <Terminal className="h-3.5 w-3.5 text-cyan-400" />
            <span>Raw Agent Output ({runId})</span>
          </span>
          {parsed && !parsed.timed_out && (
            <span
              className={`rounded-full border px-2 py-0.5 text-[10px] ${
                parsed.exit_code === 0
                  ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-300"
                  : "border-rose-500/40 bg-rose-500/10 text-rose-300"
              }`}
            >
              exit {parsed.exit_code}
            </span>
          )}
          {parsed?.timed_out && (
            <span className="rounded-full border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] text-amber-200">
              timed out
            </span>
          )}
        </div>
        <button
          type="button"
          disabled={downloading}
          onClick={onDownload}
          className="inline-flex items-center gap-1 rounded border border-cyan-500/40 bg-cyan-500/10 px-2 py-0.5 font-mono text-[11px] text-cyan-200 hover:bg-cyan-500/20 disabled:opacity-50"
        >
          <Download className="h-3 w-3" />
          <span>{downloading ? "Downloading..." : "Download full artifact"}</span>
        </button>
      </div>

      {entry?.loading ? (
        <div className="text-slate-400">Loading full raw output artifact...</div>
      ) : entry?.error ? (
        <div className="rounded border border-rose-500/30 bg-rose-500/10 px-2.5 py-1.5 text-rose-200">
          {entry.error}
        </div>
      ) : parsed ? (
        <div className="space-y-2.5">
          {parsed.error && (
            <div className="rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 font-mono text-rose-200">
              Error: {parsed.error}
            </div>
          )}
          <div>
            <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-slate-400">
              Stdout / Model Response
            </div>
            <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
              {parsed.stdout || "(empty stdout)"}
            </pre>
          </div>
          {parsed.parsed_text && parsed.parsed_text !== parsed.stdout && (
            <div>
              <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-slate-400">
                Extracted Agent Text
              </div>
              <pre className="max-h-60 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                {parsed.parsed_text}
              </pre>
            </div>
          )}
          {parsed.stderr && (
            <div>
              <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-amber-300">
                Stderr
              </div>
              <pre className="max-h-48 overflow-auto rounded border border-amber-500/30 bg-amber-500/5 p-2.5 font-mono text-xs leading-relaxed text-amber-100 whitespace-pre-wrap">
                {parsed.stderr}
              </pre>
            </div>
          )}
        </div>
      ) : entry?.rawText !== null && entry?.rawText !== undefined ? (
        <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
          {entry.rawText || "(empty artifact)"}
        </pre>
      ) : (
        <div className="text-slate-400">No raw output loaded.</div>
      )}
    </div>
  );
}

export function RetroPage({ principal: propPrincipal }: RetroPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [status, setStatus] = useState<RetroStatusResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [triggerBusy, setTriggerBusy] = useState(false);
  const [triggerFailure, setTriggerFailure] =
    useState<TriggerFailureInfo | null>(null);
  const [lastSummary, setLastSummary] = useState<RetroSummary | null>(null);

  const [expandedKeys, setExpandedKeys] = useState<Record<string, boolean>>({});
  const [rawOutputsByArtifactId, setRawOutputsByArtifactId] = useState<
    Record<string, RawOutputCacheEntry>
  >({});
  const rawOutputRequestStateRef = useRef<Map<string, "loading" | "loaded">>(
    new Map()
  );
  const [downloadingArtifactId, setDownloadingArtifactId] = useState<
    string | null
  >(null);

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

  const loadRawOutputArtifact = useCallback(
    (runId: string, artifactId: string) => {
      if (!runId || !artifactId) {
        return;
      }
      if (rawOutputRequestStateRef.current.has(artifactId)) {
        return;
      }
      rawOutputRequestStateRef.current.set(artifactId, "loading");

      setRawOutputsByArtifactId((prev) => ({
        ...prev,
        [artifactId]: {
          loading: true,
          error: null,
          parsed: null,
          rawText: null,
        },
      }));

      fetchRunArtifact(runId, artifactId)
        .then((text) => {
          rawOutputRequestStateRef.current.set(artifactId, "loaded");
          setRawOutputsByArtifactId((prev) => ({
            ...prev,
            [artifactId]: {
              loading: false,
              error: null,
              parsed: parseRawOutputContent(text),
              rawText: text,
            },
          }));
        })
        .catch((err: unknown) => {
          rawOutputRequestStateRef.current.delete(artifactId);
          setRawOutputsByArtifactId((prev) => ({
            ...prev,
            [artifactId]: {
              loading: false,
              error:
                err instanceof Error
                  ? err.message
                  : "Failed to load raw agent output",
              parsed: null,
              rawText: null,
            },
          }));
        });
    },
    []
  );

  const toggleRawOutput = useCallback(
    (key: string, runId: string, artifactId: string) => {
      const nextOpen = !expandedKeys[key];
      setExpandedKeys((prev) => ({ ...prev, [key]: !prev[key] }));
      if (nextOpen) {
        loadRawOutputArtifact(runId, artifactId);
      }
    },
    [expandedKeys, loadRawOutputArtifact]
  );

  const handleDownloadArtifact = useCallback(
    async (runId: string, artifactId: string) => {
      setDownloadingArtifactId(artifactId);
      try {
        await downloadArtifactAuthenticated(
          runId,
          artifactId,
          `${runId}-retro-${artifactId}.json`
        );
      } catch (err) {
        setTriggerFailure((prev) => ({
          ...(prev ?? { message: "" }),
          message:
            err instanceof Error
              ? err.message
              : "Failed to download raw output artifact",
        }));
      } finally {
        setDownloadingArtifactId((curr) =>
          curr === artifactId ? null : curr
        );
      }
    },
    []
  );

  const isOperator = resolvedPrincipal?.role === "operator";

  const handleTrigger = async (mode: "apply" | "scan") => {
    if (!isOperator) {
      return;
    }
    setTriggerBusy(true);
    setTriggerFailure(null);
    try {
      const summary = await triggerRetro(mode);
      setLastSummary(summary);
      await loadRetro();
    } catch (err) {
      setTriggerFailure(extractFailureDetails(err));
      await loadRetro();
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
  const capPct =
    capTotal > 0 ? Math.min(100, Math.round((capUsed / capTotal) * 100)) : 0;
  const recentRuns = status.recent_runs ?? [];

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
              <dd className="font-mono text-slate-200">
                {status.scan_cron || "—"}
              </dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-slate-400">pr_cron</dt>
              <dd className="font-mono text-slate-200">
                {status.pr_cron || "—"}
              </dd>
            </div>
            <div className="flex justify-between">
              <dt className="text-slate-400">core_repo</dt>
              <dd className="font-mono text-cyan-300">
                {status.core_repo || "—"}
              </dd>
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
            Excess proposals are automatically downgraded to GitHub issues when
            the weekly cap is reached.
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
          {triggerFailure && (
            <div className="mt-3 space-y-2 rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-2 text-xs text-rose-200">
              <div>{triggerFailure.message}</div>
              {triggerFailure.runId && triggerFailure.rawOutputArtifactId && (
                <div>
                  <button
                    type="button"
                    aria-expanded={Boolean(expandedKeys["trigger-failure"])}
                    onClick={() =>
                      toggleRawOutput(
                        "trigger-failure",
                        triggerFailure.runId!,
                        triggerFailure.rawOutputArtifactId!
                      )
                    }
                    className="inline-flex items-center gap-1 rounded border border-rose-400/50 bg-rose-950/60 px-2 py-1 font-mono text-[11px] text-rose-100 hover:bg-rose-900/60"
                  >
                    {expandedKeys["trigger-failure"] ? (
                      <ChevronDown className="h-3.5 w-3.5" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5" />
                    )}
                    <span>
                      {expandedKeys["trigger-failure"]
                        ? "Hide failure raw output"
                        : "Inspect failure raw output"}
                    </span>
                  </button>
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {triggerFailure &&
        triggerFailure.runId &&
        triggerFailure.rawOutputArtifactId &&
        expandedKeys["trigger-failure"] && (
          <RetroRawOutputPanel
            runId={triggerFailure.runId}
            artifactId={triggerFailure.rawOutputArtifactId}
            entry={rawOutputsByArtifactId[triggerFailure.rawOutputArtifactId]}
            downloading={
              downloadingArtifactId === triggerFailure.rawOutputArtifactId
            }
            onDownload={() =>
              void handleDownloadArtifact(
                triggerFailure.runId!,
                triggerFailure.rawOutputArtifactId!
              )
            }
          />
        )}

      {/* Latest Trigger Summary */}
      {lastSummary && (
        <section className="rounded-xl border border-cyan-500/30 bg-cyan-500/10 p-5 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-cyan-100">
              Retro Run Completed:{" "}
              <span className="font-mono">{lastSummary.run_id}</span>
            </h3>
            <div className="flex flex-wrap items-center gap-2">
              <span className="rounded bg-slate-900/80 px-2 py-0.5 font-mono text-xs text-cyan-300">
                mode={lastSummary.mode} · actor={lastSummary.trigger_actor}
              </span>
              {lastSummary.raw_output_artifact_id && (
                <button
                  type="button"
                  aria-expanded={Boolean(expandedKeys["last-summary"])}
                  onClick={() =>
                    toggleRawOutput(
                      "last-summary",
                      lastSummary.run_id,
                      lastSummary.raw_output_artifact_id!
                    )
                  }
                  className="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-[11px] text-slate-200 hover:border-cyan-500/50 hover:text-cyan-200"
                >
                  {expandedKeys["last-summary"] ? (
                    <ChevronDown className="h-3.5 w-3.5" />
                  ) : (
                    <ChevronRight className="h-3.5 w-3.5" />
                  )}
                  <span>
                    {expandedKeys["last-summary"]
                      ? "Hide raw output"
                      : "Raw output"}
                  </span>
                </button>
              )}
            </div>
          </div>
          <div className="grid gap-2 sm:grid-cols-3 lg:grid-cols-6 text-xs">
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
          {lastSummary.raw_output_artifact_id &&
            expandedKeys["last-summary"] && (
              <RetroRawOutputPanel
                runId={lastSummary.run_id}
                artifactId={lastSummary.raw_output_artifact_id}
                entry={
                  rawOutputsByArtifactId[lastSummary.raw_output_artifact_id]
                }
                downloading={
                  downloadingArtifactId === lastSummary.raw_output_artifact_id
                }
                onDownload={() =>
                  void handleDownloadArtifact(
                    lastSummary.run_id,
                    lastSummary.raw_output_artifact_id!
                  )
                }
              />
            )}
        </section>
      )}

      {/* Recent Retro Runs (including failed runs with raw output artifacts) */}
      {recentRuns.length > 0 && (
        <section className="overflow-hidden rounded-xl border border-slate-800/90 bg-slate-900/50">
          <div className="flex items-center gap-2 border-b border-slate-800/80 px-5 py-3.5">
            <Terminal className="h-4 w-4 text-cyan-400" />
            <h3 className="text-sm font-semibold text-slate-100">
              Recent Retro Runs
            </h3>
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-slate-800 text-slate-400">
                  <th className="px-5 py-2.5 font-medium">Run ID</th>
                  <th className="px-4 py-2.5 font-medium">Mode</th>
                  <th className="px-4 py-2.5 font-medium">Status</th>
                  <th className="px-4 py-2.5 font-medium">Error</th>
                  <th className="px-4 py-2.5 font-medium">Finished</th>
                  <th className="px-5 py-2.5 font-medium">Raw Output</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/70">
                {recentRuns.map((run) => {
                  const rowKey = `recent-${run.run_id}`;
                  const isExpanded = Boolean(expandedKeys[rowKey]);
                  const artId = run.raw_output_artifact_id;
                  return (
                    <Fragment key={run.run_id}>
                      <tr className="text-slate-200">
                        <td className="px-5 py-3 font-mono text-slate-100">
                          {run.run_id}
                        </td>
                        <td className="px-4 py-3 font-mono text-slate-300">
                          {run.mode || "—"}
                        </td>
                        <td className="px-4 py-3">
                          <span
                            className={`inline-flex rounded-full border px-2 py-0.5 font-mono text-[11px] ${
                              run.status === "failed"
                                ? "border-rose-500/40 bg-rose-500/10 text-rose-300"
                                : "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
                            }`}
                          >
                            {run.status}
                          </span>
                        </td>
                        <td className="px-4 py-3 font-mono text-rose-200">
                          {run.error || "—"}
                        </td>
                        <td className="px-4 py-3 font-mono text-slate-400">
                          {formatTimestamp(run.created_at)}
                        </td>
                        <td className="px-5 py-3">
                          {artId ? (
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              onClick={() =>
                                toggleRawOutput(rowKey, run.run_id, artId)
                              }
                              className="inline-flex items-center gap-1 rounded-md border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-[11px] text-slate-200 hover:border-cyan-500/50 hover:text-cyan-200"
                            >
                              {isExpanded ? (
                                <ChevronDown className="h-3.5 w-3.5" />
                              ) : (
                                <ChevronRight className="h-3.5 w-3.5" />
                              )}
                              <span>
                                {isExpanded ? "Hide output" : "Raw output"}
                              </span>
                            </button>
                          ) : (
                            <span className="font-mono text-[11px] text-slate-500">
                              —
                            </span>
                          )}
                        </td>
                      </tr>
                      {isExpanded && artId && (
                        <tr className="bg-slate-950/60">
                          <td colSpan={6} className="px-5 py-3">
                            <RetroRawOutputPanel
                              runId={run.run_id}
                              artifactId={artId}
                              entry={rawOutputsByArtifactId[artId]}
                              downloading={downloadingArtifactId === artId}
                              onDownload={() =>
                                void handleDownloadArtifact(run.run_id, artId)
                              }
                            />
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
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
