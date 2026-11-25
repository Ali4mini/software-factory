import {
  FormEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  Activity,
  AlertCircle,
  ArrowLeft,
  Check,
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
  Sparkles,
  Terminal,
  X,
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
  SubscriptionUsage,
  answerGate,
  cancelRun,
  cleanRerunRun,
  fetchMe,
  fetchRunArtifact,
  fetchRunDetail,
  fetchRunEvents,
  fetchSubscriptionUsage,
  rerunRun,
} from "../api/client";
import { LiveAgentDrawer } from "../components/LiveAgentDrawer";
import { PipelineProgress } from "../components/PipelineProgress";
import { StatusPill } from "../components/StatusPill";
import { useEventStream } from "../hooks/useEventStream";
import {
  autoMergeStatus,
  extractGateQuestions,
  extractStepSummary,
  formatCostOrSubscription,
  formatDuration,
  formatTimestamp,
  formatTokenCount,
  isTerminalRunStatus,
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
  onSelectRun?: (runId: string) => void;
  onRunUpdated?: () => void;
}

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

function StepStatusIcon({ status }: { status: string }) {
  switch (status) {
    case "completed":
    case "done":
      return <CheckCircle2 className="h-4 w-4 shrink-0 text-[#34D399]" />;
    case "waiting_human":
      return <AlertCircle className="h-4 w-4 shrink-0 text-[#B4F224]" />;
    case "failed":
      return <XCircle className="h-4 w-4 shrink-0 text-[#F87171]" />;
    case "running":
      return (
        <span className="flex h-4 w-4 shrink-0 items-center justify-center">
          <span className="h-2.5 w-2.5 animate-pulse rounded-full bg-[#38BDF8]" />
        </span>
      );
    default:
      return <Clock className="h-4 w-4 shrink-0 text-[#71717A]" />;
  }
}

export function RunDetailPage({
  runId,
  principal: propPrincipal,
  onBack,
  onSelectRun,
  onRunUpdated,
}: RunDetailPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [run, setRun] = useState<Run | null>(null);
  const [steps, setSteps] = useState<Step[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [initialEvents, setInitialEvents] = useState<FactoryEvent[]>([]);
  const [eventLogOpen, setEventLogOpen] = useState(false);
  const [eventsLoading, setEventsLoading] = useState(false);
  const [eventsLoaded, setEventsLoaded] = useState(false);
  const [eventsError, setEventsError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [subscriptions, setSubscriptions] = useState<SubscriptionUsage[]>([]);

  const [selectedArtifactId, setSelectedArtifactId] = useState<string | null>(
    null
  );
  const [artifactContent, setArtifactContent] = useState<string>("");
  const [artifactLoading, setArtifactLoading] = useState<boolean>(false);
  const [artifactError, setArtifactError] = useState<string | null>(null);

  const [expandedStepIds, setExpandedStepIds] = useState<
    Record<string, boolean>
  >({});
  const [expandedSummaryIds, setExpandedSummaryIds] = useState<
    Record<string, boolean>
  >({});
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
  const [selectedOptions, setSelectedOptions] = useState<
    Record<number, string>
  >({});
  const [startTierInput, setStartTierInput] = useState<string>("");
  const [actionBusy, setActionBusy] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [actionNotice, setActionNotice] = useState<string | null>(null);
  const [liveDrawerOpen, setLiveDrawerOpen] = useState(false);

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
      const detailRes = await fetchRunDetail(runId);
      setRun(detailRes.run);
      setSteps(detailRes.steps ?? []);
      setArtifacts(detailRes.artifacts ?? []);
      setError(null);
      setSelectedArtifactId((prev) => {
        if (prev && (detailRes.artifacts ?? []).some((a) => a.id === prev)) {
          return prev;
        }
        return null;
      });
      if (
        detailRes.run.status === "waiting_human" &&
        extractGateQuestions([], detailRes.steps ?? []).questions.length === 0
      ) {
        try {
          const eventsRes = await fetchRunEvents(runId);
          setInitialEvents(eventsRes.events ?? []);
          setEventsLoaded(true);
        } catch {
          // Best-effort fallback for legacy waiting_human runs without step summary questions.
        }
      }
    } catch (err) {
      setError(
        err instanceof Error ? err.message : "Failed to load run details"
      );
    } finally {
      setLoading(false);
    }
  }, [runId]);

  const loadEvents = useCallback(async () => {
    setEventsLoading(true);
    setEventsError(null);
    try {
      const eventsRes = await fetchRunEvents(runId);
      setInitialEvents(eventsRes.events ?? []);
      setEventsLoaded(true);
    } catch (err) {
      setEventsError(
        err instanceof Error ? err.message : "Failed to load events"
      );
    } finally {
      setEventsLoading(false);
    }
  }, [runId]);

  useEffect(() => {
    setLoading(true);
    setSelectedArtifactId(null);
    setArtifactContent("");
    setInitialEvents([]);
    setEventLogOpen(false);
    setEventsLoaded(false);
    setEventsError(null);
    setExpandedStepIds({});
    setExpandedSummaryIds({});
    setRawOutputsByArtifactId({});
    rawOutputRequestStateRef.current.clear();
    void loadRunData();
    fetchSubscriptionUsage()
      .then((res) => setSubscriptions(res.subscriptions ?? []))
      .catch(() => setSubscriptions([]));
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

  const gatePrompt = useMemo(
    () => extractGateQuestions(mergedEvents, steps),
    [mergedEvents, steps]
  );

  const handleSelectGateOption = (qIdx: number, option: string) => {
    const nextSelected = { ...selectedOptions, [qIdx]: option };
    setSelectedOptions(nextSelected);
    if (gatePrompt.questions.length <= 1) {
      setAnswerText(option);
      return;
    }
    const formatted = gatePrompt.questions
      .map((q, idx) => {
        const chosen = nextSelected[idx];
        return chosen ? `${idx + 1}. ${q.question}\nAnswer: ${chosen}` : null;
      })
      .filter((line): line is string => line !== null)
      .join("\n\n");
    setAnswerText(formatted);
  };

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
    async (artifactId: string, label: string) => {
      setDownloadingArtifactId(artifactId);
      try {
        await downloadArtifactAuthenticated(
          runId,
          artifactId,
          `${runId}-${label}-${artifactId}`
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
      const resolvedStepId =
        stepId || artifacts.find((a) => a.id === artifactId)?.step_id;
      if (resolvedStepId) {
        setExpandedStepIds((prev) => ({ ...prev, [resolvedStepId]: true }));
        loadRawOutputArtifact(artifactId);
        return;
      }
      setSelectedArtifactId(artifactId);
    },
    [artifacts, loadRawOutputArtifact]
  );

  const isOperator =
    resolvedPrincipal?.role === "operator" ||
    resolvedPrincipal?.role === "admin";

  const submitAnswerText = async (text: string) => {
    if (!isOperator || !text.trim()) {
      return;
    }
    setActionBusy(true);
    setActionError(null);
    setActionNotice(null);
    try {
      await answerGate(runId, text.trim());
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

  const handleAnswerSubmit = async (e: FormEvent) => {
    e.preventDefault();
    await submitAnswerText(answerText);
  };

  const handleApproveGate = async () => {
    await submitAnswerText(answerText.trim() || "Approved — proceed.");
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
      setActionNotice("Run queued for retry.");
      await loadRunData();
      onRunUpdated?.();
    } catch (err) {
      setActionError(
        err instanceof APIError ? err.message : "Failed to retry run"
      );
    } finally {
      setActionBusy(false);
    }
  };

  const handleCleanRerun = async () => {
    if (!isOperator) {
      return;
    }
    setActionBusy(true);
    setActionError(null);
    setActionNotice(null);
    try {
      const created = await cleanRerunRun(runId);
      setActionNotice(`Clean re-run queued as ${created.run_id}.`);
      onRunUpdated?.();
      if (onSelectRun) {
        onSelectRun(created.run_id);
      } else {
        await loadRunData();
      }
    } catch (err) {
      setActionError(
        err instanceof APIError ? err.message : "Failed to start clean re-run"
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
          className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#131316] px-3 py-1.5 text-xs font-medium text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED]"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-6 font-mono text-xs text-[#71717A]">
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
          className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#131316] px-3 py-1.5 text-xs font-medium text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED]"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>
        <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 p-6 text-xs text-[#F87171]">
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
  const selectedArtifact =
    artifacts.find((a) => a.id === selectedArtifactId) ?? null;

  return (
    <div className="space-y-5">
      {/* Navigation & Stream Breadcrumb */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <button
          type="button"
          onClick={onBack}
          className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#131316] px-3 py-1.5 text-xs font-medium text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>Back to Runs</span>
        </button>

        <div className="flex items-center gap-2 font-mono text-[11px] text-[#71717A]">
          <span
            className={`h-1.5 w-1.5 rounded-full ${
              stream.status === "connected"
                ? "bg-[#34D399]"
                : stream.status === "reconnecting"
                  ? "animate-pulse bg-[#FBBF24]"
                  : "bg-[#71717A]"
            }`}
          />
          <span>Stream: {stream.status}</span>
        </div>
      </div>

      {/* Header Card */}
      <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
          <div className="min-w-0 space-y-2.5">
            <div className="flex flex-wrap items-center gap-2">
              <StatusPill status={run.status} size="md" />
              <span
                className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-medium ${mergeInfo.classes}`}
              >
                {mergeInfo.label}
              </span>
              <span
                className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 font-mono text-[11px] ${
                  isHighRisk
                    ? "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
                    : "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                }`}
              >
                {isHighRisk ? (
                  <ShieldAlert className="h-3 w-3" />
                ) : (
                  <ShieldCheck className="h-3 w-3" />
                )}
                <span>Risk: {run.risk_level || "low"}</span>
              </span>
              {run.sandbox_mode && (
                <span
                  data-testid="run-sandbox-mode-badge"
                  className="inline-flex items-center gap-1 rounded-full border border-[#26262A] bg-[#18181B] px-2.5 py-0.5 font-mono text-[11px] font-medium text-[#A1A1AA]"
                >
                  <span>Mode: {run.sandbox_mode}</span>
                </span>
              )}
            </div>

            <h2 className="text-lg font-semibold tracking-tight text-[#EDEDED]">
              #{run.issue_number} {run.issue_title}
            </h2>

            <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 font-mono text-xs tabular-nums text-[#A1A1AA]">
              <span className="text-[#EDEDED]">{run.id}</span>
              <span className="inline-flex items-center gap-1">
                <GitBranch className="h-3.5 w-3.5 text-[#71717A]" />
                {run.branch}
              </span>
              <span className="text-[#71717A]">
                Tier {run.current_tier} · Attempt {run.attempt_count}
              </span>
              <span className="inline-flex items-center gap-1 text-[#A1A1AA]">
                <Clock className="h-3.5 w-3.5 text-[#71717A]" />
                {formatDuration(run.created_at, run.finished_at)}
              </span>
              <span>
                {formatTokenCount(
                  stepUsageTotals.tokensIn + stepUsageTotals.tokensOut
                )}{" "}
                tokens ·{" "}
                <strong className="font-semibold text-[#EDEDED]">
                  {formatCostOrSubscription(
                    stepUsageTotals.costUSD,
                    subscriptions
                  )}
                </strong>
              </span>
            </div>
          </div>

          {/* External Links & Run Actions */}
          <div className="flex flex-wrap items-center gap-2 shrink-0">
            {safeIssueUrl && (
              <a
                href={safeIssueUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 font-mono text-xs text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
              >
                <span>Issue #{run.issue_number}</span>
                <ExternalLink className="h-3 w-3" />
              </a>
            )}
            {safePrUrl && (
              <a
                href={safePrUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#38BDF8]/35 bg-[#38BDF8]/10 px-3 py-1.5 font-mono text-xs font-medium text-[#38BDF8] transition-colors hover:bg-[#38BDF8]/20"
              >
                <GitPullRequest className="h-3.5 w-3.5" />
                <span>
                  {run.pr_number ? `View PR #${run.pr_number}` : "View PR"}
                </span>
                <ExternalLink className="h-3 w-3" />
              </a>
            )}
          </div>
        </div>

        {/* Operator Action Bar */}
        <div className="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-[#26262A] pt-4">
          <div className="flex flex-wrap items-center gap-2">
            {run.status === "running" && (
              <button
                type="button"
                onClick={() => setLiveDrawerOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#4ADE80]/40 bg-[#4ADE80]/10 px-3 py-1.5 text-xs font-medium text-[#4ADE80] transition-colors hover:bg-[#4ADE80]/20"
              >
                <span className="h-2 w-2 animate-pulse rounded-full bg-[#4ADE80]" />
                <Activity className="h-3.5 w-3.5" />
                <span>Watch Live</span>
              </button>
            )}
            {!terminal && (
              <button
                type="button"
                disabled={!isOperator || actionBusy}
                onClick={() => void handleCancel()}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-1.5 text-xs font-medium text-[#F87171] transition-colors hover:bg-[#F87171]/20 disabled:cursor-not-allowed disabled:opacity-40"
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
                  className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 font-mono text-xs text-[#EDEDED] focus:border-[#B4F224] focus:outline-none disabled:opacity-40"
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
                  className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#18181B] px-3 py-1.5 text-xs font-medium text-[#EDEDED] transition-colors hover:border-[#3F3F46] disabled:cursor-not-allowed disabled:opacity-40"
                >
                  <RotateCcw className="h-3.5 w-3.5 text-[#A1A1AA]" />
                  <span>Retry</span>
                </button>
                <button
                  type="button"
                  disabled={!isOperator || actionBusy}
                  onClick={() => void handleCleanRerun()}
                  title="Start a brand-new run from spec without modifying or deleting this run"
                  className="inline-flex items-center gap-1.5 rounded-lg border border-[#B4F224]/35 bg-[#B4F224]/10 px-3 py-1.5 text-xs font-medium text-[#B4F224] transition-colors hover:bg-[#B4F224]/20 disabled:cursor-not-allowed disabled:opacity-40"
                >
                  <Sparkles className="h-3.5 w-3.5" />
                  <span>Clean Re-run</span>
                </button>
              </div>
            )}
          </div>

          {!isOperator && (
            <span className="font-mono text-[11px] text-[#71717A]">
              Read-only ({resolvedPrincipal?.role ?? "unauthenticated"}): operator role required for actions.
            </span>
          )}
        </div>

        {actionError && (
          <div className="mt-3 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]">
            {actionError}
          </div>
        )}
        {actionNotice && (
          <div className="mt-3 rounded-lg border border-[#34D399]/35 bg-[#34D399]/10 px-3 py-2 text-xs text-[#34D399]">
            {actionNotice}
          </div>
        )}
      </section>

      {/* Prominent Human Decision Card (waiting_human) — Mobile & Desktop priority */}
      {run.status === "waiting_human" && (
        <section
          data-testid="human-decision-card"
          className="rounded-xl border border-[#B4F224]/55 bg-[#B4F224]/[0.07] p-5"
        >
          <div className="flex flex-col gap-3 sm:flex-row sm:items-start">
            <MessageSquareWarning className="mt-0.5 h-5 w-5 shrink-0 text-[#B4F224]" />
            <div className="min-w-0 flex-1 space-y-3">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="rounded-full bg-[#B4F224] px-2 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wider text-[#0A0A0B]">
                    Waiting for you
                  </span>
                  <h3 className="text-sm font-semibold text-[#EDEDED]">
                    Human Clarification Gate
                  </h3>
                </div>
                {gatePrompt.summary && (
                  <p className="mt-1.5 text-xs text-[#A1A1AA]">
                    {gatePrompt.summary}
                  </p>
                )}
                {gatePrompt.questions.length > 0 ? (
                  <div className="mt-2.5 space-y-2.5">
                    {gatePrompt.questions.map((item, qIdx) => (
                      <div
                        key={qIdx}
                        className="rounded-lg border border-[#B4F224]/30 bg-[#0E0E10] px-3.5 py-3"
                      >
                        <p className="text-sm font-medium text-[#EDEDED]">
                          {gatePrompt.questions.length > 1
                            ? `${qIdx + 1}. ${item.question}`
                            : item.question}
                        </p>
                        {item.options.length > 0 && (
                          <div className="mt-2.5 flex flex-wrap gap-2">
                            {item.options.map((opt, optIdx) => {
                              const isSelected =
                                selectedOptions[qIdx] === opt ||
                                (gatePrompt.questions.length === 1 &&
                                  answerText.trim() === opt);
                              return (
                                <button
                                  key={optIdx}
                                  type="button"
                                  disabled={!isOperator || actionBusy}
                                  onClick={() =>
                                    handleSelectGateOption(qIdx, opt)
                                  }
                                  className={`rounded-lg border px-3 py-1.5 text-left text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-40 ${
                                    isSelected
                                      ? "border-[#B4F224] bg-[#B4F224]/20 text-[#B4F224]"
                                      : "border-[#26262A] bg-[#131316] text-[#EDEDED] hover:border-[#B4F224]/50 hover:bg-[#B4F224]/10"
                                  }`}
                                >
                                  {opt}
                                </button>
                              );
                            })}
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                ) : (
                  <p className="mt-1 text-xs text-[#A1A1AA]">
                    This run is paused waiting for your decision or clarification. Submitting posts to GitHub and requeues the run.
                  </p>
                )}
              </div>

              <form
                onSubmit={(e) => void handleAnswerSubmit(e)}
                className="space-y-3"
              >
                <div>
                  <label
                    htmlFor="gate-answer-input"
                    className="block text-xs font-medium text-[#EDEDED]"
                  >
                    Clarification Answer
                  </label>
                  <textarea
                    id="gate-answer-input"
                    rows={3}
                    disabled={!isOperator || actionBusy}
                    value={answerText}
                    onChange={(e) => setAnswerText(e.target.value)}
                    placeholder="Enter clarification or decision instructions for the agent..."
                    className="mt-1.5 w-full rounded-lg border border-[#B4F224]/35 bg-[#0E0E10] px-3 py-2 text-sm text-[#EDEDED] placeholder:text-[#71717A] focus:border-[#B4F224] focus:outline-none disabled:opacity-50"
                  />
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="submit"
                    disabled={!isOperator || actionBusy || !answerText.trim()}
                    className="inline-flex items-center justify-center rounded-lg bg-[#B4F224] px-4 py-2 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    Submit Answer
                  </button>

                  <button
                    type="button"
                    disabled={!isOperator || actionBusy}
                    onClick={() => void handleApproveGate()}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-[#34D399]/40 bg-[#34D399]/10 px-3.5 py-2 text-xs font-medium text-[#34D399] transition-colors hover:bg-[#34D399]/20 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    <Check className="h-3.5 w-3.5" />
                    <span>Approve</span>
                  </button>

                  <button
                    type="button"
                    disabled={!isOperator || actionBusy}
                    onClick={() => void handleCancel()}
                    className="inline-flex items-center gap-1.5 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3.5 py-2 text-xs font-medium text-[#F87171] transition-colors hover:bg-[#F87171]/20 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    <X className="h-3.5 w-3.5" />
                    <span>Reject</span>
                  </button>

                  {!isOperator && (
                    <span className="text-xs text-[#A1A1AA]">
                      Operator role required to respond.
                    </span>
                  )}
                </div>
              </form>
            </div>
          </div>
        </section>
      )}

      {/* Main Column + Side Column */}
      <div className="grid gap-5 lg:grid-cols-[minmax(0,1fr)_360px] lg:items-start">
        {/* Left Main Column: Step Timeline + Live Event Log */}
        <div className="min-w-0 space-y-5">
          {/* Vertical Step Timeline */}
          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[#26262A] pb-3.5">
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Step Timeline
              </h3>
              <PipelineProgress
                currentStep={run.current_step}
                runStatus={run.status}
                steps={steps}
                variant="detailed"
              />
            </div>

            {steps.length === 0 ? (
              <p className="mt-4 text-xs text-[#71717A]">
                No steps recorded yet.
              </p>
            ) : (
              <div className="mt-4 space-y-3">
                {steps.map((step) => {
                  const summary = parseStepSummary(step.summary_json);
                  const stepSummaryText =
                    summary.summary?.trim() ||
                    summary.failure_reason?.trim() ||
                    null;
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
                  const isSummaryOpen = Boolean(expandedSummaryIds[step.id]);
                  const cacheEntry = rawArtifactId
                    ? rawOutputsByArtifactId[rawArtifactId]
                    : undefined;
                  const parsedRaw = cacheEntry?.parsed ?? null;
                  const effectiveExitCode =
                    parsedRaw !== null ? parsedRaw.exit_code : summary.exit_code;

                  return (
                    <div
                      key={step.id}
                      className="rounded-xl border border-[#26262A] bg-[#0E0E10] p-4"
                    >
                      {/* Card Header */}
                      <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="flex flex-wrap items-center gap-2.5">
                          <StepStatusIcon status={step.status} />
                          <span className="font-mono text-sm font-semibold text-[#EDEDED]">
                            {step.step_name}
                          </span>
                          <StatusPill
                            status={step.status}
                            label={
                              step.status === "waiting_quota"
                                ? extractStepSummary(step.summary_json) ||
                                  step.status
                                : undefined
                            }
                          />
                          <span className="rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 font-mono text-[10px] tabular-nums text-[#71717A]">
                            T{step.tier_index} · R{step.round}
                          </span>
                        </div>

                        <div className="flex flex-wrap items-center gap-2">
                          {step.status === "running" && (
                            <button
                              type="button"
                              onClick={() => setLiveDrawerOpen(true)}
                              className="inline-flex items-center gap-1.5 rounded-md border border-[#4ADE80]/40 bg-[#4ADE80]/10 px-2.5 py-1 font-mono text-[11px] font-medium text-[#4ADE80] transition-colors hover:bg-[#4ADE80]/20"
                            >
                              <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[#4ADE80]" />
                              <Activity className="h-3 w-3" />
                              <span>Watch Live</span>
                            </button>
                          )}
                          {step.status === "failed" && rawArtifactId && (
                            <button
                              type="button"
                              onClick={() =>
                                inspectRawOutputArtifact(rawArtifactId, step.id)
                              }
                              className="inline-flex items-center gap-1 rounded-md border border-[#F87171]/35 bg-[#F87171]/10 px-2 py-1 font-mono text-[11px] text-[#F87171] hover:bg-[#F87171]/20"
                            >
                              <Terminal className="h-3 w-3" />
                              <span>Inspect failure</span>
                            </button>
                          )}

                          {hasRawOutput && (
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              aria-controls={`step-raw-output-${step.id}`}
                              onClick={() =>
                                toggleStepRawOutput(step.id, rawArtifactId)
                              }
                              className="inline-flex items-center gap-1 rounded-md border border-[#26262A] bg-[#131316] px-2.5 py-1 font-mono text-[11px] text-[#EDEDED] transition-colors hover:border-[#3F3F46]"
                            >
                              {isExpanded ? (
                                <ChevronDown className="h-3.5 w-3.5 text-[#A1A1AA]" />
                              ) : (
                                <ChevronRight className="h-3.5 w-3.5 text-[#A1A1AA]" />
                              )}
                              <span>
                                {isExpanded ? "Hide output" : "Raw output"}
                              </span>
                            </button>
                          )}
                        </div>
                      </div>

                      {/* Agent, Duration, Tokens & Cost Meta Row */}
                      <div className="mt-2.5 flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-xs tabular-nums text-[#A1A1AA]">
                        <span>
                          <span className="text-[#EDEDED]">
                            {step.harness || "—"}
                          </span>
                          {step.model && (
                            <span className="text-[#71717A]">
                              {" "}
                              / <span>{step.model}</span>
                            </span>
                          )}
                        </span>
                        <span className="text-[#71717A]">
                          {formatDuration(step.started_at, step.finished_at)}
                        </span>
                        <span>
                          {formatTokenCount(step.tokens_in)} in /{" "}
                          {formatTokenCount(step.tokens_out)} out
                        </span>
                        <span className="text-[#EDEDED]">
                          {formatCostOrSubscription(
                            step.estimated_cost_usd,
                            subscriptions,
                            { harness: step.harness }
                          )}
                        </span>
                      </div>

                      {/* Expandable Summary */}
                      {stepSummaryText && (
                        <div className="mt-2.5 border-t border-[#26262A]/80 pt-2">
                          <button
                            type="button"
                            onClick={() =>
                              setExpandedSummaryIds((prev) => ({
                                ...prev,
                                [step.id]: !prev[step.id],
                              }))
                            }
                            className="inline-flex items-center gap-1 text-[11px] font-medium text-[#A1A1AA] hover:text-[#EDEDED]"
                          >
                            {isSummaryOpen ? (
                              <ChevronDown className="h-3 w-3" />
                            ) : (
                              <ChevronRight className="h-3 w-3" />
                            )}
                            <span>Step summary</span>
                          </button>
                          {isSummaryOpen ? (
                            <p className="mt-1.5 rounded-lg border border-[#26262A] bg-[#131316] px-3 py-2 font-mono text-xs leading-relaxed text-[#EDEDED]">
                              {stepSummaryText}
                            </p>
                          ) : (
                            <p className="mt-1 truncate font-mono text-xs text-[#71717A]">
                              {stepSummaryText}
                            </p>
                          )}
                        </div>
                      )}

                      {/* Raw Output Panel */}
                      {isExpanded && (
                        <div
                          id={`step-raw-output-${step.id}`}
                          data-testid={`step-raw-output-${step.id}`}
                          className="mt-3 space-y-2.5 rounded-lg border border-[#26262A] bg-[#131316] p-3"
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-2">
                            <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
                              <span className="inline-flex items-center gap-1 text-[#A1A1AA]">
                                <Terminal className="h-3.5 w-3.5 text-[#71717A]" />
                                <span>
                                  Raw Agent Output ({step.step_name})
                                </span>
                              </span>
                              {!parsedRaw?.timed_out &&
                                effectiveExitCode !== undefined && (
                                  <span
                                    className={`rounded-full border px-2 py-0.5 text-[10px] tabular-nums ${
                                      effectiveExitCode === 0
                                        ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                                        : "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
                                    }`}
                                  >
                                    exit {effectiveExitCode}
                                  </span>
                                )}
                              {parsedRaw?.timed_out && (
                                <span className="rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2 py-0.5 text-[10px] text-[#FBBF24]">
                                  timed out
                                </span>
                              )}
                              {summary.truncated && (
                                <span className="rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2 py-0.5 text-[10px] text-[#FBBF24]">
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
                                  className="rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED]"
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
                                      `${step.step_name}.json`
                                    )
                                  }
                                  className="inline-flex items-center gap-1 rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED] hover:border-[#3F3F46] disabled:opacity-50"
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
                            <div className="text-xs text-[#71717A]">
                              Loading full raw output artifact...
                            </div>
                          ) : cacheEntry?.error ? (
                            <div className="space-y-2">
                              <div className="rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2.5 py-1.5 text-xs text-[#F87171]">
                                {cacheEntry.error}
                              </div>
                              {summary.raw_output_preview && (
                                <div>
                                  <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
                                    Inline Preview
                                  </div>
                                  <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs text-[#EDEDED] whitespace-pre-wrap">
                                    {summary.raw_output_preview}
                                  </pre>
                                </div>
                              )}
                            </div>
                          ) : parsedRaw ? (
                            <div className="space-y-2.5">
                              {parsedRaw.error && (
                                <div className="rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2.5 py-1.5 font-mono text-xs text-[#F87171]">
                                  Error: {parsedRaw.error}
                                </div>
                              )}
                              <div>
                                <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
                                  Stdout / Model Response
                                </div>
                                <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                                  {parsedRaw.stdout || "(empty stdout)"}
                                </pre>
                              </div>
                              {parsedRaw.parsed_text &&
                                parsedRaw.parsed_text !== parsedRaw.stdout && (
                                  <div>
                                    <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
                                      Extracted Agent Text
                                    </div>
                                    <pre className="max-h-60 overflow-auto rounded border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                                      {parsedRaw.parsed_text}
                                    </pre>
                                  </div>
                                )}
                              {parsedRaw.stderr && (
                                <div>
                                  <div className="mb-1 font-mono text-[10px] uppercase tracking-wide text-[#FBBF24]">
                                    Stderr
                                  </div>
                                  <pre className="max-h-48 overflow-auto rounded border border-[#FBBF24]/25 bg-[#FBBF24]/5 p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                                    {parsedRaw.stderr}
                                  </pre>
                                </div>
                              )}
                            </div>
                          ) : cacheEntry?.rawText !== null &&
                            cacheEntry?.rawText !== undefined ? (
                            <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                              {cacheEntry.rawText || "(empty artifact)"}
                            </pre>
                          ) : summary.raw_output_preview ? (
                            <pre className="max-h-72 overflow-auto rounded border border-[#26262A] bg-[#0E0E10] p-2.5 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                              {summary.raw_output_preview}
                            </pre>
                          ) : (
                            <div className="text-xs text-[#71717A]">
                              No raw output available.
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </section>

          {/* Timestamped Monospace Event Log (lazy-loaded on demand) */}
          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <div className="flex items-center justify-between border-b border-[#26262A] pb-3">
              <div className="flex items-center gap-2">
                <h3 className="text-sm font-semibold text-[#EDEDED]">
                  Event Log
                </h3>
                {eventsLoaded && (
                  <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
                    {mergedEvents.length} events
                  </span>
                )}
              </div>
              <button
                type="button"
                onClick={() => {
                  const next = !eventLogOpen;
                  setEventLogOpen(next);
                  if (next && !eventsLoaded && !eventsLoading) {
                    void loadEvents();
                  }
                }}
                className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 font-mono text-[11px] text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
              >
                {eventLogOpen ? "Hide Event Log" : "Show Event Log"}
              </button>
            </div>

            {!eventLogOpen ? (
              <p className="mt-3 text-xs text-[#71717A]">
                Event log is not pre-loaded. Click &ldquo;Show Event Log&rdquo; to load run events.
              </p>
            ) : eventsLoading ? (
              <p className="mt-4 text-xs text-[#71717A]">
                Loading events...
              </p>
            ) : eventsError ? (
              <p className="mt-4 text-xs text-[#F87171]">{eventsError}</p>
            ) : mergedEvents.length === 0 ? (
              <p className="mt-4 text-xs text-[#71717A]">
                No events recorded yet.
              </p>
            ) : (
              <div className="mt-3 max-h-[26rem] space-y-2 overflow-y-auto pr-1">
                {mergedEvents.map((ev, idx) => {
                  const rawArtId = parseEventRawOutputArtifactId(ev.payload_json);
                  return (
                    <div
                      key={ev.id > 0 ? ev.id : `live-${idx}`}
                      className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 font-mono text-xs"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="tabular-nums text-[#52525B]">
                            #{ev.id || "•"}
                          </span>
                          <span className="font-semibold text-[#EDEDED]">
                            {ev.event_type}
                          </span>
                          <span className="rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 text-[10px] text-[#A1A1AA]">
                            {ev.actor_type}:{ev.actor_id}
                          </span>
                        </div>
                        <span className="text-[11px] tabular-nums text-[#71717A]">
                          {formatTimestamp(ev.created_at)}
                        </span>
                      </div>
                      {ev.payload_json && ev.payload_json !== "{}" && (
                        <pre className="mt-2 overflow-x-auto text-[11px] text-[#A1A1AA] whitespace-pre-wrap">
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
                            className="inline-flex items-center gap-1 rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2 py-0.5 text-[11px] text-[#F87171] hover:bg-[#F87171]/20"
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

        {/* Right Side Column: Risk Card + Artifacts List */}
        <aside className="space-y-5">
          {/* Risk Card */}
          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <div className="flex items-center justify-between border-b border-[#26262A] pb-3">
              <h3 className="text-sm font-semibold text-[#EDEDED]">Risk</h3>
              <span
                className={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-medium ${
                  isHighRisk
                    ? "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
                    : "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                }`}
              >
                {isHighRisk ? (
                  <ShieldAlert className="h-3 w-3" />
                ) : (
                  <ShieldCheck className="h-3 w-3" />
                )}
                <span>{isHighRisk ? "High" : "Low"}</span>
              </span>
            </div>

            <div className="mt-3 space-y-2.5 text-xs">
              <div className="flex items-center justify-between">
                <span className="text-[#71717A]">Merge policy</span>
                <span
                  className={`rounded-full border px-2 py-0.5 text-[11px] font-medium ${mergeInfo.classes}`}
                >
                  {mergeInfo.label}
                </span>
              </div>

              <div>
                <div className="text-[11px] font-medium text-[#71717A]">
                  Reasons
                </div>
                {run.risk_reasons && run.risk_reasons.length > 0 ? (
                  <ul className="mt-1.5 space-y-1">
                    {run.risk_reasons.map((reason, idx) => (
                      <li
                        key={idx}
                        className="rounded-md border border-[#FBBF24]/25 bg-[#FBBF24]/10 px-2.5 py-1.5 font-mono text-[11px] text-[#FBBF24]"
                      >
                        {reason}
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p className="mt-1 text-xs text-[#71717A]">
                    No elevated risk signals detected.
                  </p>
                )}
              </div>
            </div>
          </section>

          {/* Artifacts Card */}
          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <div className="flex items-center justify-between border-b border-[#26262A] pb-3">
              <div className="flex items-center gap-2">
                <FileText className="h-4 w-4 text-[#A1A1AA]" />
                <h3 className="text-sm font-semibold text-[#EDEDED]">
                  Artifacts
                </h3>
              </div>
              <span className="font-mono text-[11px] tabular-nums text-[#71717A]">
                {artifacts.length}
              </span>
            </div>

            {artifacts.length === 0 ? (
              <p className="mt-4 text-xs text-[#71717A]">
                No artifacts recorded yet.
              </p>
            ) : (
              <div className="mt-3 space-y-3">
                <div className="space-y-1.5">
                  {artifacts.map((art) => {
                    const active = art.id === selectedArtifactId;
                    const busyDownload = downloadingArtifactId === art.id;
                    return (
                      <div
                        key={art.id}
                        className={`flex items-center gap-1.5 rounded-lg border p-1 transition-colors ${
                          active
                            ? "border-[#3F3F46] bg-[#18181B]"
                            : "border-[#26262A] bg-[#0E0E10]"
                        }`}
                      >
                        <button
                          type="button"
                          onClick={() => setSelectedArtifactId(art.id)}
                          className={`min-w-0 flex-1 truncate rounded px-2 py-1 text-left font-mono text-xs ${
                            active ? "text-[#EDEDED]" : "text-[#A1A1AA] hover:text-[#EDEDED]"
                          }`}
                        >
                          {artifactButtonLabel(art, stepsById)}
                        </button>
                        <button
                          type="button"
                          disabled={busyDownload}
                          aria-label="Download artifact"
                          title="Download artifact"
                          onClick={() =>
                            void handleDownloadArtifact(art.id, art.kind)
                          }
                          className="shrink-0 rounded p-1.5 text-[#71717A] transition-colors hover:bg-[#26262A] hover:text-[#EDEDED] disabled:opacity-40"
                        >
                          <Download className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    );
                  })}
                </div>

                {selectedArtifact && (
                  <div className="truncate font-mono text-[10px] text-[#71717A]">
                    {selectedArtifact.content_path} · sha256:{" "}
                    {selectedArtifact.sha256.slice(0, 12)}
                  </div>
                )}

                {artifactLoading ? (
                  <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 font-mono text-xs text-[#71717A]">
                    Loading artifact...
                  </div>
                ) : artifactError ? (
                  <div className="rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 p-3 text-xs text-[#F87171]">
                    {artifactError}
                  </div>
                ) : (
                  <pre className="max-h-80 overflow-auto rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 font-mono text-xs leading-relaxed text-[#EDEDED] whitespace-pre-wrap">
                    {artifactContent || "(empty artifact)"}
                  </pre>
                )}
              </div>
            )}
          </section>
        </aside>
      </div>

      {liveDrawerOpen && (
        <LiveAgentDrawer
          runId={run.id}
          issueTitle={run.issue_title}
          onClose={() => setLiveDrawerOpen(false)}
        />
      )}
    </div>
  );
}

export default RunDetailPage;
