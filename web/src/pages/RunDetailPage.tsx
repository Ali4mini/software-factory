import {
  FormEvent,
  Fragment,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  ArrowLeft,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Download,
  ExternalLink,
  FileText,
  GitBranch,
  GitPullRequest,
  MessageSquareWarning,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Terminal,
  XCircle,
} from "lucide-react";
import {
  APIError,
  Artifact,
  FactoryEvent,
  Principal,
  RawAgentOutput,
  Run,
  Step,
  StepSummary,
  answerGate,
  cancelRun,
  fetchMe,
  fetchRunArtifact,
  fetchRunDetail,
  fetchRunEvents,
  rerunRun,
} from "../api/client";
import { useEventStream } from "../hooks/useEventStream";
import {
  autoMergeStatus,
  extractStepSummary,
  formatCostUSD,
  formatDuration,
  formatTimestamp,
  formatTokenCount,
  isTerminalRunStatus,
  runStatusBadgeClasses,
  sanitizeExternalUrl,
} from "../utils/format";
import {
  downloadArtifactAuthenticated,
  parseRawOutputContent,
} from "../utils/rawOutput";

export interface RunDetailPageProps {
  runId: string;
  principal?: Principal | null;
  onBack: () => void;
  onRunUpdated?: () => void;
}

const PIPELINE_STEPS = ["spec", "build", "verify", "review", "release"];

interface RawOutputCacheEntry {
  loading: boolean;
  error: string | null;
  parsed: RawAgentOutput | null;
  rawText: string | null;
}

function parseStepSummary(raw?: string): StepSummary {
  if (!raw || raw.trim() === "" || raw.trim() === "{}") {
    return {};
  }
  try {
    const parsed = JSON.parse(raw) as StepSummary;
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

function parseEventRawOutputArtifactId(payloadJson?: string): string | null {
  if (!payloadJson || payloadJson.trim() === "" || payloadJson.trim() === "{}") {
    return null;
  }
  try {
    const parsed = JSON.parse(payloadJson) as {
      raw_output_artifact_id?: unknown;
    };
    if (
      typeof parsed?.raw_output_artifact_id === "string" &&
      parsed.raw_output_artifact_id.trim() !== ""
    ) {
      return parsed.raw_output_artifact_id.trim();
    }
  } catch {
    // Ignore malformed event payload JSON.
  }
  return null;
}

function artifactButtonLabel(
  art: Artifact,
  stepsById: Map<string, Step>
): string {
  if (art.step_id) {
    const step = stepsById.get(art.step_id);
    if (step) {
      return `${art.kind} (${step.step_name})`;
    }
  }
  return art.kind;
}

export function RunDetailPage({
  runId,
  principal: propPrincipal,
  onBack,
  onRunUpdated,
}: RunDetailPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [run, setRun] = useState<Run | null>(null);
  const [steps, setSteps] = useState<Step[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [initialEvents, setInitialEvents] = useState<FactoryEvent[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [selectedArtifactId, setSelectedArtifactId] = useState<string | null>(null);
  const [artifactContent, setArtifactContent] = useState<string>("");
  const [artifactLoading, setArtifactLoading] = useState<boolean>(false);
  const [artifactError, setArtifactError] = useState<string | null>(null);

  const [expandedStepIds, setExpandedStepIds] = useState<Record<string, boolean>>({});
  const [rawOutputsByArtifactId, setRawOutputsByArtifactId] = useState<
    Record<string, RawOutputCacheEntry>
  >({});
  const rawOutputRequestStateRef = useRef<Map<string, "loading" | "loaded">>(
    new Map()
  );
  const [downloadingArtifactId, setDownloadingArtifactId] = useState<
    string | null
  >(null);

  const [answerText, setAnswerText] = useState("");
  const [startTierInput, setStartTierInput] = useState<string>("");
  const [actionBusy, setActionBusy] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [actionNotice, setActionNotice] = useState<string | null>(null);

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

  const loadRunData = useCallback(async () => {
    try {
      const [detailRes, eventsRes] = await Promise.all([
        fetchRunDetail(runId),
        fetchRunEvents(runId),
      ]);
      setRun(detailRes.run);
      setSteps(detailRes.steps ?? []);
      setArtifacts(detailRes.artifacts ?? []);
      setInitialEvents(eventsRes.events ?? []);
      setError(null);
      setSelectedArtifactId((prev) => {
        if (prev && (detailRes.artifacts ?? []).some((a) => a.id === prev)) {
          return prev;
        }
        return detailRes.artifacts?.[0]?.id ?? null;
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load run details");
    } finally {
      setLoading(false);
    }
  }, [runId]);

  useEffect(() => {
    setLoading(true);
    setSelectedArtifactId(null);
    setArtifactContent("");
    setExpandedStepIds({});
    setRawOutputsByArtifactId({});
    rawOutputRequestStateRef.current.clear();
    void loadRunData();
  }, [loadRunData]);

  const stream = useEventStream({
    runId,
    onEvent: (ev) => {
      if (
        ev.event_type.startsWith("run_") ||
        ev.event_type.startsWith("step_") ||
        ev.event_type === "human_answered"
      ) {
        void loadRunData();
      }
    },
    onResync: loadRunData,
  });

  useEffect(() => {
    if (!selectedArtifactId) {
      setArtifactContent("");
      setArtifactError(null);
      return;
    }
    let cancelled = false;
    setArtifactLoading(true);
    setArtifactError(null);
    fetchRunArtifact(runId, selectedArtifactId)
      .then((text) => {
        if (!cancelled) {
          setArtifactContent(text);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setArtifactError(
            err instanceof Error ? err.message : "Failed to load artifact"
          );
          setArtifactContent("");
        }
      })
      .finally(() => {
        if (!cancelled) {
          setArtifactLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [runId, selectedArtifactId]);

  const mergedEvents = useMemo(() => {
    const byId = new Map<number, FactoryEvent>();
    for (const ev of initialEvents) {
      byId.set(ev.id, ev);
    }
    for (const ev of stream.events) {
      if (ev.id > 0) {
        byId.set(ev.id, ev);
      }
    }
    const list = Array.from(byId.values()).sort((a, b) => a.id - b.id);
    for (const ev of stream.events) {
      if (ev.id <= 0) {
        list.push(ev);
      }
    }
    return list;
  }, [initialEvents, stream.events]);

  const stepUsageTotals = useMemo(() => {
    let tokensIn = 0;
    let tokensOut = 0;
    let costUSD = 0;
    for (const step of steps) {
      tokensIn += step.tokens_in ?? 0;
      tokensOut += step.tokens_out ?? 0;
      costUSD += step.estimated_cost_usd ?? 0;
    }
    return {
      tokensIn,
      tokensOut,
      costUSD,
    };
  }, [steps]);

  const stepsById = useMemo(() => {
    const map = new Map<string, Step>();
    for (const s of steps) {
      map.set(s.id, s);
    }
    return map;
  }, [steps]);

  const rawArtifactByStepId = useMemo(() => {
    const map = new Map<string, Artifact>();
    for (const art of artifacts) {
      if (art.kind === "raw_output" && art.step_id) {
        map.set(art.step_id, art);
      }
    }
    return map;
  }, [artifacts]);

  const loadRawOutputArtifact = useCallback(
    (artifactId: string) => {
      if (!artifactId) {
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
    [runId]
  );

  const toggleStepRawOutput = useCallback(
    (stepId: string, artifactId?: string) => {
      const nextOpen = !expandedStepIds[stepId];
      setExpandedStepIds((prev) => ({ ...prev, [stepId]: !prev[stepId] }));
      if (nextOpen && artifactId) {
        loadRawOutputArtifact(artifactId);
      }
    },
    [expandedStepIds, loadRawOutputArtifact]
  );

  const handleDownloadArtifact = useCallback(
    async (artifactId: string, stepName: string) => {
      setDownloadingArtifactId(artifactId);
      try {
        await downloadArtifactAuthenticated(
          runId,
          artifactId,
          `${runId}-${stepName}-${artifactId}.json`
        );
      } catch (err) {
        setActionError(
          err instanceof Error
            ? err.message
            : "Failed to download raw output artifact"
        );
      } finally {
        setDownloadingArtifactId((curr) =>
          curr === artifactId ? null : curr
        );
      }
    },
    [runId]
  );

  const inspectRawOutputArtifact = useCallback(
    (artifactId: string, stepId?: string) => {
      setSelectedArtifactId(artifactId);
      const resolvedStepId =
        stepId || artifacts.find((a) => a.id === artifactId)?.step_id;
      if (resolvedStepId) {
        setExpandedStepIds((prev) => ({ ...prev, [resolvedStepId]: true }));
        loadRawOutputArtifact(artifactId);
      }
    },
    [artifacts, loadRawOutputArtifact]
  );

  const isOperator = resolvedPrincipal?.role === "operator";

  const handleAnswerSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (!isOperator || !answerText.trim()) {
      return;
    }
    setActionBusy(true);
    setActionError(null);
    setActionNotice(null);
    try {
      await answerGate(runId, answerText.trim());
      setAnswerText("");
      setActionNotice("Clarification answer submitted and run requeued.");
      await loadRunData();
      onRunUpdated?.();
    } catch (err) {
      setActionError(
        err instanceof APIError ? err.message : "Failed to submit answer"
      );
    } finally {
      setActionBusy(false);
    }
  };

  const handleCancel = async () => {
    if (!isOperator) {
      return;
    }
    setActionBusy(true);
    setActionError(null);
    setActionNotice(null);
    try {
      await cancelRun(runId);
      setActionNotice("Run cancelled.");
      await loadRunData();
      onRunUpdated?.();
    } catch (err) {
      setActionError(
        err instanceof APIError ? err.message : "Failed to cancel run"
      );
    } finally {
      setActionBusy(false);
    }
  };

  const handleRerun = async () => {
    if (!isOperator) {
      return;
    }
    setActionBusy(true);
    setActionError(null);
    setActionNotice(null);
    try {
      const parsedTier =
        startTierInput.trim() !== ""
          ? Number.parseInt(startTierInput.trim(), 10)
          : undefined;
      await rerunRun(runId, Number.isNaN(parsedTier) ? undefined : parsedTier);
      setActionNotice("Run queued for rerun.");
      await loadRunData();
      onRunUpdated?.();
    } catch (err) {
      setActionError(
        err instanceof APIError ? err.message : "Failed to rerun"
      );
    } finally {
      setActionBusy(false);
    }
  };

  if (loading) {
    return (
      <div className="space-y-4">
        <button
          type="button"
          onClick={onBack}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>
        <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-6 text-sm text-slate-400">
          Loading run {runId}...
        </div>
      </div>
    );
  }

  if (error || !run) {
    return (
      <div className="space-y-4">
        <button
          type="button"
          onClick={onBack}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>
        <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm text-rose-200">
          {error || "Run not found."}
        </div>
      </div>
    );
  }

  const safeIssueUrl = sanitizeExternalUrl(run.issue_url);
  const safePrUrl = sanitizeExternalUrl(run.pr_url);
  const mergeInfo = autoMergeStatus(run);
  const terminal = isTerminalRunStatus(run.status);
  const isHighRisk = run.risk_level === "high";
  const selectedArtifact = artifacts.find((a) => a.id === selectedArtifactId) ?? null;

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between gap-3">
        <button
          type="button"
          onClick={onBack}
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>
        <span className="font-mono text-xs text-slate-400">
          Stream: {stream.status}
        </span>
      </div>

      {/* Run Header */}
      <section className="rounded-xl border border-slate-800/90 bg-slate-900/60 p-6">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-2.5">
              <span
                className={`inline-flex items-center rounded-full border px-2.5 py-0.5 font-mono text-xs font-medium ${runStatusBadgeClasses(run.status)}`}
              >
                {run.status}
              </span>
              <span
                className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-xs font-medium ${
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
              <span
                className={`inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-medium ${mergeInfo.classes}`}
              >
                {mergeInfo.label}
              </span>
            </div>

            <h2 className="text-lg font-semibold text-slate-100">
              #{run.issue_number} {run.issue_title}
            </h2>

            <div className="flex flex-wrap items-center gap-4 text-xs text-slate-400">
              <span className="font-mono text-slate-300">{run.id}</span>
              <span className="inline-flex items-center gap-1 font-mono">
                <GitBranch className="h-3.5 w-3.5 text-slate-500" />
                {run.branch}
              </span>
              <span className="font-mono">
                Tier {run.current_tier} · Attempt {run.attempt_count}
              </span>
              <span className="inline-flex items-center gap-1 font-mono">
                <Clock className="h-3.5 w-3.5 text-slate-500" />
                {formatDuration(run.created_at, run.finished_at)}
              </span>
              <span className="font-mono">
                {formatTokenCount(stepUsageTotals.tokensIn + stepUsageTotals.tokensOut)} tokens ·{" "}
                <strong className="text-slate-200">
                  {formatCostUSD(stepUsageTotals.costUSD)}
                </strong>
              </span>
            </div>

            {run.risk_reasons && run.risk_reasons.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 pt-1">
                <span className="text-xs font-medium text-amber-300">
                  Risk reasons:
                </span>
                {run.risk_reasons.map((reason, idx) => (
                  <span
                    key={idx}
                    className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-xs text-amber-200"
                  >
                    {reason}
                  </span>
                ))}
              </div>
            )}
          </div>

          {/* Direct GitHub Issue & PR Links */}
          <div className="flex flex-wrap items-center gap-2">
            {safeIssueUrl && (
              <a
                href={safeIssueUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs font-medium text-slate-200 hover:border-cyan-500/50 hover:text-cyan-300"
              >
                <span>Issue #{run.issue_number}</span>
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
            )}
            {safePrUrl && (
              <a
                href={safePrUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1.5 rounded-lg border border-cyan-500/40 bg-cyan-500/15 px-3 py-2 text-xs font-semibold text-cyan-200 hover:bg-cyan-500/25"
              >
                <GitPullRequest className="h-4 w-4" />
                <span>{run.pr_number ? `PR #${run.pr_number}` : "Open GitHub PR"}</span>
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
            )}
          </div>
        </div>

        {/* Operator Action Controls */}
        <div className="mt-5 flex flex-wrap items-center justify-between gap-3 border-t border-slate-800/80 pt-4">
          <div className="flex flex-wrap items-center gap-2">
            {!terminal && (
              <button
                type="button"
                disabled={!isOperator || actionBusy}
                onClick={() => void handleCancel()}
                className="inline-flex items-center gap-1.5 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-200 hover:bg-rose-500/20 disabled:cursor-not-allowed disabled:opacity-40"
              >
                <XCircle className="h-3.5 w-3.5" />
                <span>Cancel Run</span>
              </button>
            )}

            {run.status !== "running" && (
              <div className="flex items-center gap-2">
                <select
                  aria-label="Start tier override"
                  disabled={!isOperator || actionBusy}
                  value={startTierInput}
                  onChange={(e) => setStartTierInput(e.target.value)}
                  className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200 disabled:opacity-40"
                >
                  <option value="">Default tier (0)</option>
                  <option value="0">Tier 0</option>
                  <option value="1">Tier 1</option>
                  <option value="2">Tier 2</option>
                  <option value="3">Tier 3</option>
                </select>
                <button
                  type="button"
                  disabled={!isOperator || actionBusy}
                  onClick={() => void handleRerun()}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-cyan-500/40 bg-cyan-500/10 px-3 py-1.5 text-xs font-medium text-cyan-200 hover:bg-cyan-500/20 disabled:cursor-not-allowed disabled:opacity-40"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  <span>Rerun</span>
                </button>
              </div>
            )}
          </div>

          {!isOperator && (
            <span className="text-xs text-slate-400">
              Read-only view ({resolvedPrincipal?.role ?? "unauthenticated"}): operator role required for mutations.
            </span>
          )}
        </div>

        {actionError && (
          <div className="mt-3 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
            {actionError}
          </div>
        )}
        {actionNotice && (
          <div className="mt-3 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-200">
            {actionNotice}
          </div>
        )}
      </section>

      {/* Human Clarification Gate */}
      {run.status === "waiting_human" && (
        <section className="rounded-xl border border-amber-500/40 bg-amber-500/10 p-5">
          <div className="flex items-start gap-3">
            <MessageSquareWarning className="mt-0.5 h-5 w-5 shrink-0 text-amber-300" />
            <div className="flex-1 space-y-3">
              <div>
                <h3 className="text-sm font-semibold text-amber-200">
                  Human Clarification Gate
                </h3>
                <p className="mt-0.5 text-xs text-amber-100/80">
                  This run is paused waiting for operator clarification. Submitting an answer posts a comment on GitHub and requeues the run.
                </p>
              </div>
              <form
                onSubmit={(e) => void handleAnswerSubmit(e)}
                className="space-y-2.5"
              >
                <label
                  htmlFor="gate-answer-input"
                  className="block text-xs font-medium text-amber-200"
                >
                  Clarification Answer
                </label>
                <textarea
                  id="gate-answer-input"
                  rows={3}
                  disabled={!isOperator || actionBusy}
                  value={answerText}
                  onChange={(e) => setAnswerText(e.target.value)}
                  placeholder="Enter your clarification or decision for the planner..."
                  className="w-full rounded-lg border border-amber-500/40 bg-slate-950 px-3 py-2 text-sm text-slate-100 placeholder:text-slate-500 focus:border-amber-400 focus:outline-none disabled:opacity-50"
                />
                <div className="flex items-center gap-3">
                  <button
                    type="submit"
                    disabled={!isOperator || actionBusy || !answerText.trim()}
                    className="rounded-lg bg-amber-500 px-4 py-1.5 text-xs font-semibold text-slate-950 hover:bg-amber-400 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    Submit Answer
                  </button>
                  {!isOperator && (
                    <span className="text-xs text-amber-200/80">
                      Operator role required to submit gate answers.
                    </span>
                  )}
                </div>
              </form>
            </div>
          </div>
        </section>
      )}

      {/* Pipeline Phases & Step Timeline */}
      <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
          <h3 className="text-sm font-semibold text-slate-100">Step Timeline</h3>
          <div className="flex flex-wrap items-center gap-1.5">
            {PIPELINE_STEPS.map((phase, idx) => {
              const active = run.current_step === phase;
              const completed = steps.some(
                (s) => s.step_name === phase && (s.status === "completed" || s.status === "done")
              );
              return (
                <div key={phase} className="flex items-center gap-1.5">
                  <span
                    className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[11px] ${
                      active
                        ? "border-cyan-500/50 bg-cyan-500/15 text-cyan-200"
                        : completed
                          ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
                          : "border-slate-800 bg-slate-950 text-slate-500"
                    }`}
                  >
                    {completed && <CheckCircle2 className="h-3 w-3" />}
                    {phase}
                  </span>
                  {idx < PIPELINE_STEPS.length - 1 && (
                    <span className="text-slate-600">→</span>
                  )}
                </div>
              );
            })}
          </div>
        </div>

        {steps.length === 0 ? (
          <p className="mt-4 text-xs text-slate-400">No steps recorded yet.</p>
        ) : (
          <div className="mt-4 overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-slate-800 text-slate-400">
                  <th className="py-2 pr-3 font-medium">Step</th>
                  <th className="px-3 py-2 font-medium">Status</th>
                  <th className="px-3 py-2 font-medium">Harness / Model</th>
                  <th className="px-3 py-2 font-medium">Tier / Round</th>
                  <th className="px-3 py-2 font-medium">Duration</th>
                  <th className="px-3 py-2 font-medium">Tokens</th>
                  <th className="px-3 py-2 font-medium">Cost</th>
                  <th className="pl-3 py-2 font-medium">Raw Output</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/70">
                {steps.map((step) => {
                  const summary = parseStepSummary(step.summary_json);
                  const linkedRawArtifact =
                    rawArtifactByStepId.get(step.id) ??
                    (summary.raw_output_artifact_id
                      ? artifacts.find(
                          (a) => a.id === summary.raw_output_artifact_id
                        )
                      : undefined);
                  const rawArtifactId =
                    linkedRawArtifact?.id ?? summary.raw_output_artifact_id;
                  const hasRawOutput = Boolean(
                    rawArtifactId || summary.raw_output_preview
                  );
                  const isExpanded = Boolean(expandedStepIds[step.id]);
                  const cacheEntry = rawArtifactId
                    ? rawOutputsByArtifactId[rawArtifactId]
                    : undefined;
                  const parsedRaw = cacheEntry?.parsed ?? null;
                  const effectiveExitCode =
                    parsedRaw !== null
                      ? parsedRaw.exit_code
                      : summary.exit_code;

                  return (
                    <Fragment key={step.id}>
                      <tr className="text-slate-200">
                        <td className="py-2.5 pr-3 font-mono font-semibold text-slate-100">
                          {step.step_name}
                        </td>
                        <td className="px-3 py-2.5">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span
                              className={`inline-flex rounded-full border px-2 py-0.5 font-mono text-[11px] ${runStatusBadgeClasses(step.status)}`}
                            >
                              {step.status === "waiting_quota"
                                ? extractStepSummary(step.summary_json) || step.status
                                : step.status}
                            </span>
                            {step.status === "failed" && rawArtifactId && (
                              <button
                                type="button"
                                onClick={() =>
                                  inspectRawOutputArtifact(
                                    rawArtifactId,
                                    step.id
                                  )
                                }
                                className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-1.5 py-0.5 font-mono text-[10px] text-rose-200 hover:bg-rose-500/20"
                              >
                                <Terminal className="h-3 w-3" />
                                <span>Inspect failure</span>
                              </button>
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2.5 font-mono">
                          <span className="text-slate-200">
                            {step.harness || "—"}
                          </span>
                          {step.model && (
                            <span className="ml-1.5 text-slate-400">
                              / <span>{step.model}</span>
                            </span>
                          )}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-slate-300">
                          T{step.tier_index} · R{step.round}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-slate-300">
                          {formatDuration(step.started_at, step.finished_at)}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-slate-300">
                          {formatTokenCount(step.tokens_in)} in /{" "}
                          {formatTokenCount(step.tokens_out)} out
                        </td>
                        <td className="px-3 py-2.5 font-mono text-slate-300">
                          {formatCostUSD(step.estimated_cost_usd)}
                        </td>
                        <td className="pl-3 py-2.5">
                          {hasRawOutput ? (
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              aria-controls={`step-raw-output-${step.id}`}
                              onClick={() =>
                                toggleStepRawOutput(step.id, rawArtifactId)
                              }
                              className="inline-flex items-center gap-1 rounded-md border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-[11px] text-slate-200 hover:border-cyan-500/50 hover:text-cyan-200"
                            >
                              {isExpanded ? (
                                <ChevronDown className="h-3.5 w-3.5" />
                              ) : (
                                <ChevronRight className="h-3.5 w-3.5" />
                              )}
                              <span>{isExpanded ? "Hide output" : "Raw output"}</span>
                            </button>
                          ) : (
                            <span className="font-mono text-[11px] text-slate-500">
                              —
                            </span>
                          )}
                        </td>
                      </tr>

                      {isExpanded && (
                        <tr
                          id={`step-raw-output-${step.id}`}
                          data-testid={`step-raw-output-${step.id}`}
                          className="bg-slate-950/60"
                        >
                          <td colSpan={8} className="px-4 py-3">
                            <div className="space-y-2.5 rounded-lg border border-slate-800 bg-slate-950 p-3">
                              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-2">
                                <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
                                  <span className="inline-flex items-center gap-1 text-slate-300">
                                    <Terminal className="h-3.5 w-3.5 text-cyan-400" />
                                    <span>Raw Agent Output ({step.step_name})</span>
                                  </span>
                                  {!parsedRaw?.timed_out &&
                                    effectiveExitCode !== undefined && (
                                      <span
                                        className={`rounded-full border px-2 py-0.5 text-[10px] ${
                                          effectiveExitCode === 0
                                            ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-300"
                                            : "border-rose-500/40 bg-rose-500/10 text-rose-300"
                                        }`}
                                      >
                                        exit {effectiveExitCode}
                                      </span>
                                    )}
                                  {parsedRaw?.timed_out && (
                                    <span className="rounded-full border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] text-amber-200">
                                      timed out
                                    </span>
                                  )}
                                  {summary.truncated && (
                                    <span className="rounded-full border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] text-amber-200">
                                      inline preview truncated — full copy in artifact store
                                    </span>
                                  )}
                                </div>

                                {rawArtifactId && (
                                  <div className="flex flex-wrap items-center gap-2">
                                    <button
                                      type="button"
                                      onClick={() =>
                                        setSelectedArtifactId(rawArtifactId)
                                      }
                                      className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-300 hover:border-cyan-500/50 hover:text-cyan-200"
                                    >
                                      Open in Artifacts
                                    </button>
                                    <button
                                      type="button"
                                      disabled={
                                        downloadingArtifactId === rawArtifactId
                                      }
                                      onClick={() =>
                                        void handleDownloadArtifact(
                                          rawArtifactId,
                                          step.step_name
                                        )
                                      }
                                      className="inline-flex items-center gap-1 rounded border border-cyan-500/40 bg-cyan-500/10 px-2 py-0.5 font-mono text-[11px] text-cyan-200 hover:bg-cyan-500/20 disabled:opacity-50"
                                    >
                                      <Download className="h-3 w-3" />
                                      <span>
                                        {downloadingArtifactId === rawArtifactId
                                          ? "Downloading..."
                                          : "Download full artifact"}
                                      </span>
                                    </button>
                                  </div>
                                )}
                              </div>

                              {cacheEntry?.loading ? (
                                <div className="text-xs text-slate-400">
                                  Loading full raw output artifact...
                                </div>
                              ) : cacheEntry?.error ? (
                                <div className="space-y-2">
                                  <div className="rounded border border-rose-500/30 bg-rose-500/10 px-2.5 py-1.5 text-xs text-rose-200">
                                    {cacheEntry.error}
                                  </div>
                                  {summary.raw_output_preview && (
                                    <div>
                                      <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-slate-400">
                                        Inline Preview
                                      </div>
                                      <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs text-slate-200 whitespace-pre-wrap">
                                        {summary.raw_output_preview}
                                      </pre>
                                    </div>
                                  )}
                                </div>
                              ) : parsedRaw ? (
                                <div className="space-y-2.5">
                                  {parsedRaw.error && (
                                    <div className="rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 font-mono text-xs text-rose-200">
                                      Error: {parsedRaw.error}
                                    </div>
                                  )}
                                  <div>
                                    <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-slate-400">
                                      Stdout / Model Response
                                    </div>
                                    <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                                      {parsedRaw.stdout || "(empty stdout)"}
                                    </pre>
                                  </div>
                                  {parsedRaw.parsed_text &&
                                    parsedRaw.parsed_text !== parsedRaw.stdout && (
                                      <div>
                                        <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-slate-400">
                                          Extracted Agent Text
                                        </div>
                                        <pre className="max-h-60 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                                          {parsedRaw.parsed_text}
                                        </pre>
                                      </div>
                                    )}
                                  {parsedRaw.stderr && (
                                    <div>
                                      <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-amber-300">
                                        Stderr
                                      </div>
                                      <pre className="max-h-48 overflow-auto rounded border border-amber-500/30 bg-amber-500/5 p-2.5 font-mono text-xs leading-relaxed text-amber-100 whitespace-pre-wrap">
                                        {parsedRaw.stderr}
                                      </pre>
                                    </div>
                                  )}
                                </div>
                              ) : cacheEntry?.rawText !== null &&
                                cacheEntry?.rawText !== undefined ? (
                                <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                                  {cacheEntry.rawText || "(empty artifact)"}
                                </pre>
                              ) : summary.raw_output_preview ? (
                                <pre className="max-h-72 overflow-auto rounded border border-slate-800 bg-slate-900/70 p-2.5 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                                  {summary.raw_output_preview}
                                </pre>
                              ) : (
                                <div className="text-xs text-slate-400">
                                  No raw output available.
                                </div>
                              )}
                            </div>
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Artifacts Viewer & Live Event Log */}
      <div className="grid gap-6 lg:grid-cols-2">
        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex items-center gap-2 border-b border-slate-800/80 pb-3">
            <FileText className="h-4 w-4 text-cyan-400" />
            <h3 className="text-sm font-semibold text-slate-100">Artifacts</h3>
          </div>

          {artifacts.length === 0 ? (
            <p className="mt-4 text-xs text-slate-400">No artifacts recorded yet.</p>
          ) : (
            <div className="mt-3 space-y-3">
              <div className="flex flex-wrap gap-2">
                {artifacts.map((art) => {
                  const active = art.id === selectedArtifactId;
                  return (
                    <button
                      key={art.id}
                      type="button"
                      onClick={() => setSelectedArtifactId(art.id)}
                      className={`rounded-lg border px-2.5 py-1 font-mono text-xs transition-colors ${
                        active
                          ? "border-cyan-500/50 bg-cyan-500/15 text-cyan-200"
                          : "border-slate-800 bg-slate-950 text-slate-300 hover:border-slate-700"
                      }`}
                    >
                      {artifactButtonLabel(art, stepsById)}
                    </button>
                  );
                })}
              </div>

              {selectedArtifact && (
                <div className="text-[11px] font-mono text-slate-500">
                  {selectedArtifact.content_path} · sha256:{" "}
                  {selectedArtifact.sha256.slice(0, 12)}
                </div>
              )}

              {artifactLoading ? (
                <div className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs text-slate-400">
                  Loading artifact...
                </div>
              ) : artifactError ? (
                <div className="rounded-lg border border-rose-500/30 bg-rose-500/10 p-3 text-xs text-rose-200">
                  {artifactError}
                </div>
              ) : (
                <pre className="max-h-96 overflow-auto rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-xs leading-relaxed text-slate-200 whitespace-pre-wrap">
                  {artifactContent || "(empty artifact)"}
                </pre>
              )}
            </div>
          )}
        </section>

        {/* Live Event Log */}
        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex items-center justify-between border-b border-slate-800/80 pb-3">
            <h3 className="text-sm font-semibold text-slate-100">Live Event Log</h3>
            <span className="font-mono text-xs text-slate-400">
              {mergedEvents.length} events
            </span>
          </div>

          {mergedEvents.length === 0 ? (
            <p className="mt-4 text-xs text-slate-400">No events recorded yet.</p>
          ) : (
            <div className="mt-3 max-h-[28rem] space-y-2 overflow-y-auto pr-1">
              {mergedEvents.map((ev, idx) => {
                const rawArtId = parseEventRawOutputArtifactId(ev.payload_json);
                return (
                  <div
                    key={ev.id > 0 ? ev.id : `live-${idx}`}
                    className="rounded-lg border border-slate-800 bg-slate-950/70 p-3 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-slate-500">
                          #{ev.id || "•"}
                        </span>
                        <span className="font-mono font-semibold text-cyan-300">
                          {ev.event_type}
                        </span>
                        <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-300">
                          {ev.actor_type}:{ev.actor_id}
                        </span>
                      </div>
                      <span className="font-mono text-[11px] text-slate-500">
                        {formatTimestamp(ev.created_at)}
                      </span>
                    </div>
                    {ev.payload_json && ev.payload_json !== "{}" && (
                      <pre className="mt-2 overflow-x-auto font-mono text-[11px] text-slate-300 whitespace-pre-wrap">
                        {ev.payload_json}
                      </pre>
                    )}
                    {rawArtId && (
                      <div className="mt-2">
                        <button
                          type="button"
                          onClick={() =>
                            inspectRawOutputArtifact(rawArtId, ev.step_id)
                          }
                          className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 font-mono text-[11px] text-rose-200 hover:bg-rose-500/20"
                        >
                          <Terminal className="h-3 w-3" />
                          <span>View raw output ({rawArtId})</span>
                        </button>
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </section>
      </div>
    </div>
  );
}

export default RunDetailPage;
