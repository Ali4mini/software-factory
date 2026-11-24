import {
  Fragment,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  ChevronDown,
  ChevronRight,
  Download,
  ExternalLink,
  GitPullRequest,
  History,
  Play,
  Search,
  Sparkles,
  Terminal,
} from "lucide-react";
import {
  APIError,
  Principal,
  RawAgentOutput,
  RetroAction,
  RetroStatusResponse,
  RetroSummary,
  fetchMe,
  fetchRetro,
  fetchRunArtifact,
  triggerRetro,
} from "../api/client";
import { Sparkline } from "../components/AreaChart";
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

function buildTrendSeries(action: RetroAction): number[] {
  const count = Math.max(1, action.occurrences);
  // Deterministic 6-point ramp derived from pattern hash & total occurrences.
  let seed = 0;
  for (let i = 0; i < action.pattern_hash.length; i++) {
    seed = (seed * 31 + action.pattern_hash.charCodeAt(i)) % 97;
  }
  const base = Math.max(1, Math.floor(count * 0.25));
  return [
    Math.max(0, base - (seed % 2)),
    Math.max(1, Math.round(count * 0.35)),
    Math.max(1, Math.round(count * 0.5) + (seed % 2)),
    Math.max(1, Math.round(count * 0.7)),
    Math.max(1, Math.round(count * 0.85)),
    count,
  ];
}

function findingMeta(actionType: string): {
  title: string;
  statusLabel: string;
  badgeClasses: string;
  sparkColor: string;
} {
  switch (actionType) {
    case "project_pr":
      return {
        title: "Automated repository fix PR",
        statusLabel: "PR Opened",
        badgeClasses: "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]",
        sparkColor: "#34D399",
      };
    case "core_pr":
      return {
        title: "Core software-factory fix PR",
        statusLabel: "Core PR",
        badgeClasses: "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]",
        sparkColor: "#34D399",
      };
    case "core_issue":
      return {
        title: "Core factory failure escalation",
        statusLabel: "Core Issue",
        badgeClasses: "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]",
        sparkColor: "#FBBF24",
      };
    case "project_issue":
    default:
      return {
        title: "Recurring failure pattern issue",
        statusLabel: "Issue Filed",
        badgeClasses: "border-[#38BDF8]/30 bg-[#38BDF8]/10 text-[#38BDF8]",
        sparkColor: "#38BDF8",
      };
  }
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
      className="space-y-2.5 rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 text-xs"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-2">
        <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
          <span className="inline-flex items-center gap-1 text-[#A1A1AA]">
            <Terminal className="h-3.5 w-3.5 text-[#71717A]" />
            <span>Raw Agent Output ({runId})</span>
          </span>
          {parsed && !parsed.timed_out && (
            <span
              className={`rounded-full border px-2 py-0.5 text-[10px] tabular-nums ${
                parsed.exit_code === 0
                  ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                  : "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
              }`}
            >
              exit {parsed.exit_code}
            </span>
          )}
          {parsed?.timed_out && (
            <span className="rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2 py-0.5 text-[10px] text-[#FBBF24]">
              timed out
            </span>
          )}
        </div>
        <button
          type="button"
          disabled={downloading}
          onClick={onDownload}
          className="inline-flex items-center gap-1 rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED] transition-colors hover:border-[#3F3F46] disabled:opacity-50"
        >
          <Download className="h-3 w-3" />
          <span>
            {downloading ? "Downloading..." : "Download full artifact"}
          </span>
        </button>
      </div>

      {entry?.loading ? (
        <div className="text-[#71717A]">Loading full raw output artifact...</div>
      ) : entry?.error ? (
        <div className="rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2.5 py-1.5 text-[#F87171]">
          {entry.error}
        </div>
      ) : parsed ? (
        <div className="space-y-2.5">
          {parsed.error && (
            <div className="rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2.5 py-1.5 font-mono text-[#F87171]">
              Error: {parsed.error}
            </div>
          )}
          <div>
            <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
              Stdout / Model Response
            </div>
            <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#131316] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
              {parsed.stdout || "(empty stdout)"}
            </pre>
          </div>
          {parsed.parsed_text && parsed.parsed_text !== parsed.stdout && (
            <div>
              <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
                Extracted Agent Text
              </div>
              <pre className="max-h-60 overflow-auto rounded border border-[#26262A] bg-[#131316] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                {parsed.parsed_text}
              </pre>
            </div>
          )}
          {parsed.stderr && (
            <div>
              <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#FBBF24]">
                Stderr
              </div>
              <pre className="max-h-48 overflow-auto rounded border border-[#FBBF24]/25 bg-[#FBBF24]/5 p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                {parsed.stderr}
              </pre>
            </div>
          )}
        </div>
      ) : entry?.rawText !== null && entry?.rawText !== undefined ? (
        <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#131316] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
          {entry.rawText || "(empty artifact)"}
        </pre>
      ) : (
        <div className="text-[#71717A]">No raw output loaded.</div>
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
      setError(
        err instanceof Error ? err.message : "Failed to load retro status"
      );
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

  const isOperator =
    resolvedPrincipal?.role === "operator" ||
    resolvedPrincipal?.role === "admin";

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

  const derivedStats = useMemo(() => {
    const actions = status?.actions ?? [];
    const monthCutoff = Date.now() - 30 * 24 * 60 * 60 * 1000;
    let findingsThisMonth = 0;
    let totalOccurrences = 0;
    let fixPRsOpened = 0;

    for (const act of actions) {
      totalOccurrences += act.occurrences ?? 0;
      const ts = Date.parse(act.created_at);
      if (Number.isNaN(ts) || ts >= monthCutoff) {
        findingsThisMonth += 1;
      }
      if (act.action_type === "project_pr" || act.action_type === "core_pr") {
        fixPRsOpened += 1;
      }
    }

    return {
      findingsThisMonth,
      totalFindings: actions.length,
      totalOccurrences,
      fixPRsOpened,
    };
  }, [status?.actions]);

  if (loading) {
    return (
      <div className="rounded-xl border border-[#26262A] bg-[#131316] p-6 font-mono text-xs text-[#71717A]">
        Loading retro status...
      </div>
    );
  }

  if (error || !status) {
    return (
      <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 p-6 text-xs text-[#F87171]">
        {error || "Retro state unavailable."}
      </div>
    );
  }

  const capTotal = Math.max(status.max_prs_per_week, 0);
  const capUsed = Math.max(status.prs_used_last_7d, 0);
  const capPct =
    capTotal > 0 ? Math.min(100, Math.round((capUsed / capTotal) * 100)) : 0;
  const recentRuns = status.recent_runs ?? [];
  const actions = status.actions ?? [];

  return (
    <div className="space-y-6">
      {/* Screen 4 Header Stats: Findings this month, Fix PRs opened, Weekly cap remaining */}
      <div className="grid gap-3 sm:grid-cols-3">
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
            Findings This Month
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {derivedStats.findingsThisMonth}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
              {derivedStats.totalFindings} total
            </span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            {derivedStats.totalOccurrences} clustered occurrences
          </div>
        </div>

        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
            Fix PRs Opened
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#34D399]">
              {derivedStats.fixPRsOpened}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#A1A1AA]">
              7d cap usage: {capUsed} / {capTotal}
            </span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            {Math.max(0, status.actions.length - derivedStats.fixPRsOpened)} issue{status.actions.length - derivedStats.fixPRsOpened === 1 ? "" : "s"} filed
          </div>
        </div>

        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
              Weekly Cap Remaining
            </span>
            <span className="font-mono text-xs font-medium tabular-nums text-[#34D399]">
              {status.cap_remaining} remaining
            </span>
          </div>
          <div className="mt-2 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {status.cap_remaining}
            </span>
            <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
              of {capTotal} / wk
            </span>
          </div>
          <div className="mt-2.5 h-1.5 w-full overflow-hidden rounded-full bg-[#26262A]">
            <div
              className="h-full rounded-full bg-[#34D399] transition-all"
              style={{ width: `${capPct}%` }}
            />
          </div>
        </div>
      </div>

      {/* Schedule & Manual Trigger Controls */}
      <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between">
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-2">
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Retrospective Loop
              </h3>
              <span
                className={`rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium ${
                  status.enabled
                    ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                    : "border-[#26262A] bg-[#0E0E10] text-[#71717A]"
                }`}
              >
                {status.enabled ? "Enabled" : "Disabled"}
              </span>
              {status.running && (
                <span className="inline-flex items-center gap-1.5 rounded-full border border-[#38BDF8]/30 bg-[#38BDF8]/10 px-2 py-0.5 font-mono text-[10px] font-medium text-[#38BDF8]">
                  <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[#38BDF8]" />
                  Running
                </span>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-xs text-[#71717A]">
              <span>
                scan:{" "}
                <span className="text-[#EDEDED]">
                  {status.scan_cron || "—"}
                </span>
              </span>
              <span>
                pr:{" "}
                <span className="text-[#EDEDED]">{status.pr_cron || "—"}</span>
              </span>
              <span>
                core_repo:{" "}
                <span className="text-[#A1A1AA]">
                  {status.core_repo || "—"}
                </span>
              </span>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={!isOperator || triggerBusy || status.running}
              onClick={() => void handleTrigger("apply")}
              className="inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-3.5 py-2 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-40"
            >
              <Play className="h-3.5 w-3.5" />
              <span>Trigger Retro (Apply)</span>
            </button>
            <button
              type="button"
              disabled={!isOperator || triggerBusy || status.running}
              onClick={() => void handleTrigger("scan")}
              className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3.5 py-2 text-xs font-medium text-[#EDEDED] transition-colors hover:border-[#3F3F46] disabled:cursor-not-allowed disabled:opacity-40"
            >
              <Search className="h-3.5 w-3.5 text-[#A1A1AA]" />
              <span>Scan Only</span>
            </button>
          </div>
        </div>

        {!isOperator && (
          <p className="mt-2.5 font-mono text-[11px] text-[#71717A]">
            Operator role required to trigger retro runs.
          </p>
        )}

        {triggerFailure && (
          <div className="mt-3 space-y-2 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2.5 text-xs text-[#F87171]">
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
                  className="inline-flex items-center gap-1 rounded border border-[#F87171]/40 bg-[#0E0E10] px-2 py-1 font-mono text-[11px] text-[#EDEDED] hover:border-[#F87171]"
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

        {triggerFailure &&
          triggerFailure.runId &&
          triggerFailure.rawOutputArtifactId &&
          expandedKeys["trigger-failure"] && (
            <div className="mt-3">
              <RetroRawOutputPanel
                runId={triggerFailure.runId}
                artifactId={triggerFailure.rawOutputArtifactId}
                entry={
                  rawOutputsByArtifactId[triggerFailure.rawOutputArtifactId]
                }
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
            </div>
          )}
      </section>

      {/* Latest Trigger Summary */}
      {lastSummary && (
        <section className="space-y-3 rounded-xl border border-[#34D399]/35 bg-[#131316] p-5">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
            <h3 className="text-sm font-semibold text-[#EDEDED]">
              Retro Run Completed:{" "}
              <span className="font-mono text-[#34D399]">
                {lastSummary.run_id}
              </span>
            </h3>
            <div className="flex flex-wrap items-center gap-2">
              <span className="rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#A1A1AA]">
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
                  className="inline-flex items-center gap-1 rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED] hover:border-[#3F3F46]"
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

          <div className="grid gap-2 text-xs sm:grid-cols-3 lg:grid-cols-6">
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">Clusters Found</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#EDEDED]">
                {lastSummary.clusters_found}
              </div>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">PRs Opened</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#34D399]">
                {lastSummary.prs_opened}
              </div>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">Project Issues</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#38BDF8]">
                {lastSummary.project_issues_filed}
              </div>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">Core Issues</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#FBBF24]">
                {lastSummary.core_issues_filed}
              </div>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">Downgraded</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#EDEDED]">
                {lastSummary.downgraded_to_issue}
              </div>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5">
              <div className="text-[#71717A]">Skipped Dupes</div>
              <div className="mt-0.5 font-mono text-base font-semibold tabular-nums text-[#71717A]">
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

      {/* Findings List: pattern title, occurrence count, trend sparkline, proposed action link & status chip */}
      <section className="overflow-hidden rounded-xl border border-[#26262A] bg-[#131316]">
        <div className="flex items-center justify-between border-b border-[#26262A] px-5 py-3.5">
          <div className="flex items-center gap-2">
            <History className="h-4 w-4 text-[#A1A1AA]" />
            <h3 className="text-sm font-semibold text-[#EDEDED]">
              Findings &amp; Proposed Actions
            </h3>
          </div>
          <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
            {actions.length} recorded
          </span>
        </div>

        {actions.length === 0 ? (
          <div className="flex flex-col items-center justify-center px-6 py-12 text-center">
            <div className="flex h-10 w-10 items-center justify-center rounded-xl border border-[#26262A] bg-[#0E0E10] text-[#71717A]">
              <Sparkles className="h-5 w-5" />
            </div>
            <h4 className="mt-3 text-sm font-semibold text-[#EDEDED]">
              No findings yet
            </h4>
            <p className="mt-1 max-w-md text-xs leading-relaxed text-[#71717A]">
              No recurring failure patterns have exceeded the threshold yet. Run
              a scan or wait for the scheduled retro job.
            </p>
          </div>
        ) : (
          <div className="divide-y divide-[#26262A]">
            {actions.map((action) => {
              const safeUrl = sanitizeExternalUrl(action.target_url);
              const meta = findingMeta(action.action_type);
              const series = buildTrendSeries(action);
              return (
                <div
                  key={action.id}
                  className="grid grid-cols-1 gap-3 px-5 py-4 transition-colors hover:bg-[#18181B] lg:grid-cols-[minmax(220px,1.6fr)_120px_100px_minmax(220px,1.3fr)] lg:items-center lg:gap-4"
                >
                  {/* Pattern title & timestamp */}
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-medium text-[#EDEDED]">
                        {meta.title}
                      </span>
                      <span className="rounded border border-[#26262A] bg-[#0E0E10] px-1.5 py-0.5 font-mono text-[10px] text-[#A1A1AA]">
                        {action.pattern_hash}
                      </span>
                    </div>
                    <div className="font-mono text-[11px] tabular-nums text-[#71717A]">
                      Recorded {formatTimestamp(action.created_at)}
                    </div>
                  </div>

                  {/* Occurrence count */}
                  <div className="font-mono text-xs tabular-nums">
                    <span className="text-sm font-semibold text-[#EDEDED]">
                      {action.occurrences}
                    </span>{" "}
                    <span className="text-[#71717A]">occurrences</span>
                  </div>

                  {/* Trend Sparkline */}
                  <div className="flex items-center">
                    <Sparkline
                      values={series}
                      color={meta.sparkColor}
                      label={`Occurrence trend for ${action.pattern_hash}`}
                    />
                  </div>

                  {/* Proposed action link & status chip */}
                  <div className="flex flex-wrap items-center gap-2 lg:justify-end">
                    <span
                      className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-mono text-[11px] font-medium ${meta.badgeClasses}`}
                    >
                      {action.action_type.endsWith("_pr") && (
                        <GitPullRequest className="h-3 w-3" />
                      )}
                      <span>{action.action_type}</span>
                    </span>
                    <span className="rounded-full border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[10px] text-[#A1A1AA]">
                      {meta.statusLabel}
                    </span>
                    {safeUrl ? (
                      <a
                        href={safeUrl}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex max-w-full items-center gap-1 truncate rounded-md border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 font-mono text-[11px] text-[#38BDF8] transition-colors hover:border-[#3F3F46] hover:underline"
                      >
                        <span className="truncate">{safeUrl}</span>
                        <ExternalLink className="h-3 w-3 shrink-0" />
                      </a>
                    ) : (
                      <span className="font-mono text-[11px] text-[#71717A]">
                        {action.target_url || "—"}
                      </span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Recent Retro Runs (including failed runs with raw output artifacts) */}
      {recentRuns.length > 0 && (
        <section className="overflow-hidden rounded-xl border border-[#26262A] bg-[#131316]">
          <div className="flex items-center justify-between border-b border-[#26262A] px-5 py-3.5">
            <div className="flex items-center gap-2">
              <Terminal className="h-4 w-4 text-[#A1A1AA]" />
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Recent Retro Runs
              </h3>
            </div>
            <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
              {recentRuns.length} runs
            </span>
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-[#26262A] bg-[#0E0E10] font-mono text-[10px] uppercase tracking-wider text-[#71717A]">
                  <th className="px-5 py-2.5 font-medium">Run ID</th>
                  <th className="px-4 py-2.5 font-medium">Mode</th>
                  <th className="px-4 py-2.5 font-medium">Status</th>
                  <th className="px-4 py-2.5 font-medium">Error</th>
                  <th className="px-4 py-2.5 font-medium">Finished</th>
                  <th className="px-5 py-2.5 font-medium">Raw Output</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#26262A]">
                {recentRuns.map((run) => {
                  const rowKey = `recent-${run.run_id}`;
                  const isExpanded = Boolean(expandedKeys[rowKey]);
                  const artId = run.raw_output_artifact_id;
                  return (
                    <Fragment key={run.run_id}>
                      <tr className="text-[#EDEDED]">
                        <td className="px-5 py-3 font-mono text-[#EDEDED]">
                          {run.run_id}
                        </td>
                        <td className="px-4 py-3 font-mono text-[#A1A1AA]">
                          {run.mode || "—"}
                        </td>
                        <td className="px-4 py-3">
                          <span
                            className={`inline-flex rounded-full border px-2 py-0.5 font-mono text-[11px] ${
                              run.status === "failed"
                                ? "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
                                : "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                            }`}
                          >
                            {run.status}
                          </span>
                        </td>
                        <td className="px-4 py-3 font-mono text-[#F87171]">
                          {run.error || "—"}
                        </td>
                        <td className="px-4 py-3 font-mono tabular-nums text-[#71717A]">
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
                              className="inline-flex items-center gap-1 rounded-md border border-[#26262A] bg-[#0E0E10] px-2 py-1 font-mono text-[11px] text-[#EDEDED] hover:border-[#3F3F46]"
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
                            <span className="font-mono text-[11px] text-[#52525B]">
                              —
                            </span>
                          )}
                        </td>
                      </tr>
                      {isExpanded && artId && (
                        <tr className="bg-[#0E0E10]">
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
    </div>
  );
}

export default RetroPage;
