import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Activity,
  Clock,
  Cpu,
  Layers,
  PauseCircle,
  PlayCircle,
  ShieldAlert,
  SlidersHorizontal,
  Wrench,
} from "lucide-react";
import {
  APIError,
  CapacityResponse,
  FactoryConfig,
  KnobState,
  Principal,
  Run,
  SubscriptionUsage,
  fetchCapacity,
  fetchConfig,
  fetchKnobs,
  fetchMe,
  fetchRuns,
  fetchSubscriptionUsage,
  pauseQueue,
  resumeQueue,
  updateConfig,
  updateKnob,
} from "../api/client";
import {
  AreaChart,
  ChartPoint,
  RadialLoadGauge,
} from "../components/AreaChart";
import {
  formatCostUSD,
  formatResetCountdown,
  formatTimestamp,
} from "../utils/format";

export interface CapacityPageProps {
  principal?: Principal | null;
  refreshTrigger?: number;
  pollIntervalMs?: number;
  runs?: Run[];
  onCapacityChanged?: () => void;
  onSelectRun?: (runId: string) => void;
}

function buildLast30DaySeries(runs: Run[]): {
  runsPerDay: ChartPoint[];
  spendPerDay: ChartPoint[];
  totalRuns30d: number;
  totalSpend30d: number;
} {
  const days = 30;
  const buckets = new Map<
    string,
    { label: string; runs: number; spend: number }
  >();
  const orderedKeys: string[] = [];

  const now = new Date();
  now.setHours(0, 0, 0, 0);

  for (let offset = days - 1; offset >= 0; offset--) {
    const d = new Date(now);
    d.setDate(now.getDate() - offset);
    const yyyy = d.getFullYear();
    const mm = String(d.getMonth() + 1).padStart(2, "0");
    const dd = String(d.getDate()).padStart(2, "0");
    const key = `${yyyy}-${mm}-${dd}`;
    const label = `${d.toLocaleString("en-US", { month: "short" })} ${d.getDate()}`;
    buckets.set(key, { label, runs: 0, spend: 0 });
    orderedKeys.push(key);
  }

  let totalRuns30d = 0;
  let totalSpend30d = 0;

  for (const run of runs) {
    const parsed = Date.parse(run.created_at);
    if (Number.isNaN(parsed)) continue;
    const d = new Date(parsed);
    const yyyy = d.getFullYear();
    const mm = String(d.getMonth() + 1).padStart(2, "0");
    const dd = String(d.getDate()).padStart(2, "0");
    const key = `${yyyy}-${mm}-${dd}`;
    const bucket = buckets.get(key);
    if (bucket) {
      bucket.runs += 1;
      const cost = run.estimated_cost_usd ?? 0;
      bucket.spend += cost;
      totalRuns30d += 1;
      totalSpend30d += cost;
    }
  }

  const runsPerDay: ChartPoint[] = [];
  const spendPerDay: ChartPoint[] = [];
  for (const key of orderedKeys) {
    const b = buckets.get(key)!;
    runsPerDay.push({ date: key, label: b.label, value: b.runs });
    spendPerDay.push({
      date: key,
      label: b.label,
      value: Number(b.spend.toFixed(4)),
    });
  }

  return { runsPerDay, spendPerDay, totalRuns30d, totalSpend30d };
}

const DEFAULT_CAPACITY_POLL_MS = 3000;

export function CapacityPage({
  principal: propPrincipal,
  refreshTrigger = 0,
  pollIntervalMs = DEFAULT_CAPACITY_POLL_MS,
  runs: propRuns,
  onCapacityChanged,
  onSelectRun,
}: CapacityPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [capacity, setCapacity] = useState<CapacityResponse | null>(null);
  const [knobs, setKnobs] = useState<KnobState[]>([]);
  const [subscriptions, setSubscriptions] = useState<SubscriptionUsage[]>([]);
  const [factoryConfig, setFactoryConfig] = useState<FactoryConfig | null>(null);
  const [preemptBusy, setPreemptBusy] = useState(false);
  const [localRuns, setLocalRuns] = useState<Run[]>(propRuns ?? []);
  const [draftValues, setDraftValues] = useState<Record<string, string>>({});
  const [knobErrors, setKnobErrors] = useState<Record<string, string>>({});
  const [knobBusy, setKnobBusy] = useState<Record<string, boolean>>({});
  const [knobNotice, setKnobNotice] = useState<string | null>(null);

  const [queueBusy, setQueueBusy] = useState(false);
  const [queueError, setQueueError] = useState<string | null>(null);

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (propRuns !== undefined) {
      setLocalRuns(propRuns);
    }
  }, [propRuns]);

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

  const loadState = useCallback(async () => {
    try {
      const [capRes, knobsRes, subRes, cfgRes] = await Promise.all([
        fetchCapacity(),
        fetchKnobs(),
        fetchSubscriptionUsage().catch(() => ({ subscriptions: [] })),
        fetchConfig().catch(() => null),
      ]);
      setCapacity(capRes);
      setSubscriptions(subRes.subscriptions ?? []);
      if (cfgRes?.config) {
        setFactoryConfig(cfgRes.config);
      }
      const list = knobsRes.knobs ?? [];
      setKnobs(list);
      setDraftValues((prev) => {
        const next: Record<string, string> = {};
        for (const k of list) {
          next[k.key] = prev[k.key] ?? String(k.value);
        }
        return next;
      });
      setError(null);

      if (propRuns === undefined) {
        try {
          const runsRes = await fetchRuns({ limit: 200 });
          setLocalRuns(runsRes.runs ?? []);
        } catch {
          // Keep charts zeroed gracefully when runs history is unavailable.
        }
      }
    } catch (err) {
      setError(
        err instanceof Error ? err.message : "Failed to load capacity state"
      );
    } finally {
      setLoading(false);
    }
  }, [propRuns]);

  useEffect(() => {
    setLoading(true);
    void loadState();
  }, [loadState]);

  useEffect(() => {
    if (refreshTrigger > 0) {
      void loadState();
    }
  }, [refreshTrigger, loadState]);

  useEffect(() => {
    if (pollIntervalMs <= 0) {
      return;
    }
    const timer = window.setInterval(() => {
      void loadState();
    }, pollIntervalMs);
    return () => {
      window.clearInterval(timer);
    };
  }, [pollIntervalMs, loadState]);

  const isOperator =
    resolvedPrincipal?.role === "operator" ||
    resolvedPrincipal?.role === "admin";

  const handleQueueToggle = async (pause: boolean) => {
    if (!isOperator) {
      return;
    }
    setQueueBusy(true);
    setQueueError(null);
    try {
      if (pause) {
        await pauseQueue();
      } else {
        await resumeQueue();
      }
      await loadState();
      onCapacityChanged?.();
    } catch (err) {
      setQueueError(
        err instanceof APIError ? err.message : "Failed to update queue state"
      );
    } finally {
      setQueueBusy(false);
    }
  };

  const handleKnobApply = async (knob: KnobState) => {
    if (!isOperator) {
      return;
    }
    const raw = (draftValues[knob.key] ?? "").trim();
    const parsed = Number(raw);
    if (!Number.isInteger(parsed) || raw === "") {
      setKnobErrors((prev) => ({
        ...prev,
        [knob.key]: "Value must be an integer.",
      }));
      return;
    }
    if (parsed < knob.min || parsed > knob.max) {
      setKnobErrors((prev) => ({
        ...prev,
        [knob.key]: `Value must be between ${knob.min} and ${knob.max}.`,
      }));
      return;
    }

    setKnobErrors((prev) => {
      const next = { ...prev };
      delete next[knob.key];
      return next;
    });
    setKnobBusy((prev) => ({ ...prev, [knob.key]: true }));
    setKnobNotice(null);

    try {
      const updated = await updateKnob(knob.key, parsed);
      setKnobs((prev) =>
        prev.map((k) => (k.key === updated.key ? updated : k))
      );
      setDraftValues((prev) => ({
        ...prev,
        [updated.key]: String(updated.value),
      }));
      setKnobNotice(`Updated ${updated.key} to ${updated.value}.`);
      await loadState();
      onCapacityChanged?.();
    } catch (err) {
      setKnobErrors((prev) => ({
        ...prev,
        [knob.key]:
          err instanceof APIError ? err.message : "Failed to update knob",
      }));
    } finally {
      setKnobBusy((prev) => ({ ...prev, [knob.key]: false }));
    }
  };

  const chartData = useMemo(
    () => buildLast30DaySeries(localRuns),
    [localRuns]
  );

  const queueStats = useMemo(() => {
    let queued = 0;
    let waitingHuman = 0;
    let waitingQuota = 0;
    for (const run of localRuns) {
      if (run.status === "queued") queued += 1;
      else if (run.status === "waiting_human") waitingHuman += 1;
      else if (run.status === "waiting_quota") waitingQuota += 1;
    }
    return { queued, waitingHuman, waitingQuota };
  }, [localRuns]);

  if (loading) {
    return (
      <div className="rounded-xl border border-[#26262A] bg-[#131316] p-6 font-mono text-xs text-[#71717A]">
        Loading capacity &amp; runtime knobs...
      </div>
    );
  }

  if (error || !capacity) {
    return (
      <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 p-6 text-xs text-[#F87171]">
        {error || "Capacity data unavailable."}
      </div>
    );
  }

  const concurrencyKnob = knobs.find((k) => k.key === "concurrency");
  const maxSlots = Math.max(
    1,
    concurrencyKnob?.value ?? Math.max(1, capacity.active_runs)
  );
  const usedSlots = Math.max(0, capacity.active_runs);

  const admissionBadge = capacity.queue_paused
    ? {
        label: "Paused",
        classes: "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]",
      }
    : capacity.preemption.preempted
      ? {
          label: "Preempted",
          classes: "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]",
        }
      : {
          label: "Admitting",
          classes: "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]",
        };

  const agentActive = capacity.agent_active ?? capacity.active_runs;
  const agentLimit =
    capacity.agent_limit ??
    knobs.find((k) => k.key === "concurrency")?.value ??
    1;
  const verifyActive = capacity.verify_active ?? 0;
  const verifyLimit =
    capacity.verify_limit ??
    knobs.find((k) => k.key === "verify_concurrency")?.value ??
    2;
  const verifyQueued = capacity.verify_queued ?? 0;
  const waitingSlot = capacity.waiting_slot ?? 0;
  const waitingModel = capacity.waiting_model ?? 0;
  const waitingHuman = capacity.waiting_human ?? 0;
  const sandboxBackend = capacity.tenant_caps.backend || "docker";

  const agentPct = Math.min(100, Math.round((agentActive / Math.max(1, agentLimit)) * 100));
  const verifyPct = Math.min(100, Math.round((verifyActive / Math.max(1, verifyLimit)) * 100));

  return (
    <div className="space-y-6">
      {/* Top Capacity Snapshot: Host Load Gauge, Sandbox Slots, Queue Depth, Active Runs */}
      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
        {/* Host Load Gauge Card */}
        <div className="flex items-center gap-4 rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <RadialLoadGauge
            ratio={capacity.preemption.load_avg_ratio}
            preempted={capacity.preemption.preempted}
          />
          <div className="min-w-0 flex-1 space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
                Host Load
              </span>
              <span
                className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium ${admissionBadge.classes}`}
              >
                {capacity.preemption.preempted ? (
                  <ShieldAlert className="h-3 w-3" />
                ) : (
                  <Activity className="h-3 w-3" />
                )}
                <span>{admissionBadge.label}</span>
              </span>
            </div>
            <div className="font-mono text-sm font-semibold tabular-nums text-[#EDEDED]">
              {capacity.preemption.free_mem_mb} MB{" "}
              <span className="text-[11px] font-normal text-[#71717A]">
                free RAM
              </span>
            </div>
            <div className="font-mono text-[11px] tabular-nums text-[#71717A]">
              ratio {capacity.preemption.load_avg_ratio.toFixed(2)} · streak{" "}
              {capacity.preemption.healthy_streak}
            </div>
            <div className="truncate font-mono text-[10px] text-[#71717A]">
              CI:{" "}
              {capacity.preemption.active_ci_process ||
                capacity.preemption.active_lock_file ||
                "Idle"}
            </div>
            {capacity.preemption.reason && (
              <p className="text-[11px] text-[#F87171]">
                {capacity.preemption.reason}
              </p>
            )}
            {factoryConfig && (
              <div className="pt-1">
                <button
                  type="button"
                  disabled={!isOperator || preemptBusy}
                  onClick={async () => {
                    if (!factoryConfig) return;
                    setPreemptBusy(true);
                    try {
                      const nextEnabled = !factoryConfig.preemption.enabled;
                      const res = await updateConfig({
                        preemption: {
                          ...factoryConfig.preemption,
                          enabled: nextEnabled,
                        },
                      });
                      setFactoryConfig(res.config);
                      await loadState();
                      onCapacityChanged?.();
                    } catch (err) {
                      setError(
                        err instanceof APIError
                          ? err.message
                          : "Failed to toggle preemption"
                      );
                    } finally {
                      setPreemptBusy(false);
                    }
                  }}
                  className={`rounded-md border px-2 py-0.5 font-mono text-[10px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-45 ${
                    factoryConfig.preemption.enabled
                      ? "border-[#3F3F46] bg-[#0E0E10] text-[#A1A1AA] hover:border-[#FBBF24]/50 hover:text-[#FBBF24]"
                      : "border-[#FBBF24]/40 bg-[#FBBF24]/10 text-[#FBBF24] hover:bg-[#FBBF24]/20"
                  }`}
                >
                  {preemptBusy
                    ? "Updating..."
                    : factoryConfig.preemption.enabled
                      ? "Preemption: ON (click to disable)"
                      : "Preemption: OFF (click to enable)"}
                </button>
              </div>
            )}
          </div>
        </div>

        {/* Sandbox Slots Card */}
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
              Sandbox Slots
            </span>
            <Layers className="h-4 w-4 text-[#71717A]" />
          </div>
          <div className="mt-2 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {usedSlots}
            </span>
            <span className="font-mono text-sm tabular-nums text-[#71717A]">
              / {maxSlots} max
            </span>
          </div>
          <div
            className="mt-2.5 grid gap-1.5"
            style={{
              gridTemplateColumns: `repeat(${Math.min(maxSlots, 8)}, minmax(0, 1fr))`,
            }}
            aria-label={`${usedSlots} of ${maxSlots} sandbox slots in use`}
          >
            {Array.from({ length: Math.min(maxSlots, 8) }).map((_, idx) => {
              const active = idx < usedSlots;
              return (
                <div
                  key={idx}
                  className={`h-2 rounded-sm border ${
                    active
                      ? "border-[#38BDF8]/50 bg-[#38BDF8]/70"
                      : "border-[#26262A] bg-[#0E0E10]"
                  }`}
                />
              );
            })}
          </div>
          <div className="mt-2.5 font-mono text-[11px] tabular-nums text-[#71717A]">
            {capacity.tenant_caps.cpu_limit} CPU ·{" "}
            {capacity.tenant_caps.memory_limit} RAM · backend: {sandboxBackend} · io{" "}
            {capacity.tenant_caps.io_weight}
          </div>
        </div>

        {/* Queue Depth & Controls Card */}
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
              Queue Depth
            </span>
            <Cpu className="h-4 w-4 text-[#71717A]" />
          </div>
          <div className="mt-2 flex items-baseline gap-2">
            <span className="font-mono text-2xl font-semibold tabular-nums text-[#EDEDED]">
              {queueStats.queued}
            </span>
            <span className="font-mono text-[11px] text-[#71717A]">queued</span>
          </div>
          <div className="mt-1 font-mono text-[11px] tabular-nums text-[#71717A]">
            <span
              className={
                queueStats.waitingHuman > 0 ? "text-[#B4F224]" : "text-[#71717A]"
              }
            >
              {queueStats.waitingHuman} waiting decision
            </span>{" "}
            · {queueStats.waitingQuota} quota wait
          </div>
          <div className="mt-3 flex flex-wrap gap-2">
            <button
              type="button"
              disabled={!isOperator || queueBusy || capacity.queue_paused}
              onClick={() => void handleQueueToggle(true)}
              className="inline-flex items-center gap-1 rounded-lg border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2.5 py-1 text-[11px] font-medium text-[#FBBF24] transition-colors hover:bg-[#FBBF24]/20 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <PauseCircle className="h-3 w-3" />
              <span>Pause Queue</span>
            </button>
            <button
              type="button"
              disabled={!isOperator || queueBusy || !capacity.queue_paused}
              onClick={() => void handleQueueToggle(false)}
              className="inline-flex items-center gap-1 rounded-lg border border-[#34D399]/35 bg-[#34D399]/10 px-2.5 py-1 text-[11px] font-medium text-[#34D399] transition-colors hover:bg-[#34D399]/20 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <PlayCircle className="h-3 w-3" />
              <span>Resume Queue</span>
            </button>
          </div>
          {queueError && (
            <div className="mt-2 rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2 py-1 text-[11px] text-[#F87171]">
              {queueError}
            </div>
          )}
        </div>

        {/* Active Run IDs Card */}
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
              Active Sandboxes
            </span>
            <span className="font-mono text-xs tabular-nums text-[#38BDF8]">
              {capacity.active_runs} active
            </span>
          </div>
          {(capacity.active_run_ids ?? []).length === 0 ? (
            <p className="mt-3 text-xs text-[#71717A]">
              No active sandboxes currently running.
            </p>
          ) : (
            <ul className="mt-3 flex flex-wrap gap-1.5">
              {capacity.active_run_ids.map((id) => (
                <li key={id}>
                  {onSelectRun ? (
                    <button
                      type="button"
                      onClick={() => onSelectRun(id)}
                      className="rounded-md border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 font-mono text-xs text-[#EDEDED] transition-colors hover:border-[#3F3F46] hover:text-[#38BDF8]"
                    >
                      {id}
                    </button>
                  ) : (
                    <span className="inline-block rounded-md border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 font-mono text-xs text-[#EDEDED]">
                      {id}
                    </span>
                  )}
                </li>
              ))}
            </ul>
          )}
          {!isOperator && (
            <p className="mt-3 font-mono text-[10px] text-[#71717A]">
              Operator role required for queue &amp; knob changes.
            </p>
          )}
        </div>
      </div>

      {subscriptions.length > 0 && (
        <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
          <div className="mb-3 flex items-center justify-between gap-2">
            <h3 className="text-xs font-semibold uppercase tracking-wider text-[#A1A1AA]">
              Subscription Usage &amp; Rate Limits
            </h3>
            <span className="font-mono text-[11px] text-[#71717A]">
              Live OAuth quota
            </span>
          </div>
          <div className="grid gap-4 md:grid-cols-2">
            {subscriptions.map((sub) => (
              <div
                key={sub.provider}
                className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-4"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-semibold text-[#EDEDED]">
                    {sub.label}
                  </span>
                  <span
                    className={`rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium ${
                      sub.limit_reached || !sub.allowed
                        ? "border-[#F87171]/40 bg-[#F87171]/15 text-[#F87171]"
                        : "border-[#34D399]/35 bg-[#34D399]/10 text-[#34D399]"
                    }`}
                  >
                    {sub.limit_reached || !sub.allowed ? "limit reached" : "active"}
                  </span>
                </div>
                {sub.error ? (
                  <p className="mt-2 text-xs text-[#FBBF24]">{sub.error}</p>
                ) : (
                  <div className="mt-3 space-y-3">
                    {sub.windows.map((win) => {
                      const remaining = Math.min(
                        100,
                        Math.max(0, Math.round(100 - win.used_percent))
                      );
                      const barColor =
                        remaining <= 10
                          ? "bg-[#F87171]"
                          : remaining <= 30
                            ? "bg-[#FBBF24]"
                            : "bg-[#B4F224]";
                      return (
                        <div key={win.id}>
                          <div className="flex items-center justify-between text-xs">
                            <span className="text-[#A1A1AA]">{win.label}</span>
                            <span className="font-mono tabular-nums text-[#EDEDED]">
                              {remaining}% left ·{" "}
                              <span className="text-[#71717A]">
                                resets in {formatResetCountdown(win.reset_after_seconds)}
                              </span>
                            </span>
                          </div>
                          <div className="mt-1.5 h-2 w-full overflow-hidden rounded-full bg-[#26262A]">
                            <div
                              className={`h-full rounded-full transition-all ${barColor}`}
                              style={{ width: `${remaining}%` }}
                            />
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            ))}
          </div>
        </section>
      )}

      {/* Two-Tier Concurrency & Wait Breakdown */}
      <div className="grid gap-4 lg:grid-cols-3" data-testid="two-tier-capacity">
        <section
          className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
          data-testid="light-tier-card"
        >
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Layers className="h-4 w-4 text-[#38BDF8]" />
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Light Tier · Agent Slots
              </h3>
            </div>
            <span className="font-mono text-sm font-semibold tabular-nums text-[#38BDF8]">
              {agentActive} / {agentLimit}
            </span>
          </div>
          <p className="mt-1.5 text-xs text-[#A1A1AA]">
            Runs in progress (planning, coding, reviewing — LLM-bound).
          </p>
          <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-[#0E0E10]">
            <div
              className="h-full rounded-full bg-[#38BDF8] transition-all"
              style={{ width: `${agentPct}%` }}
            />
          </div>
        </section>

        <section
          className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
          data-testid="heavy-tier-card"
        >
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Wrench className="h-4 w-4 text-[#FBBF24]" />
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Heavy Tier · Verify Slots
              </h3>
            </div>
            <span className="font-mono text-sm font-semibold tabular-nums text-[#FBBF24]">
              {verifyActive} / {verifyLimit}
            </span>
          </div>
          <p className="mt-1.5 text-xs text-[#A1A1AA]">
            Build, test, and lint executions (CPU/RAM-bound).
          </p>
          <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-[#0E0E10]">
            <div
              className="h-full rounded-full bg-[#FBBF24] transition-all"
              style={{ width: `${verifyPct}%` }}
            />
          </div>
          <div className="mt-2.5 flex flex-col gap-1 font-mono text-[11px] text-[#71717A]">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span>
                verify queue:{" "}
                <strong className={verifyQueued > 0 ? "text-[#FBBF24]" : "text-[#A1A1AA]"}>
                  {verifyQueued} queued
                </strong>
              </span>
              {(capacity.verify_active_run_ids ?? []).length > 0 && (
                <span className="truncate text-[#A1A1AA]">
                  active: {capacity.verify_active_run_ids!.join(", ")}
                </span>
              )}
            </div>
            {(capacity.verify_queued_run_ids ?? []).length > 0 && (
              <span className="truncate text-[#FBBF24]" data-testid="verify-queued-run-ids">
                queued: {capacity.verify_queued_run_ids!.join(", ")}
              </span>
            )}
          </div>
        </section>

        <section
          className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
          data-testid="waiting-breakdown-card"
        >
          <div className="flex items-center gap-2">
            <Clock className="h-4 w-4 text-[#A1A1AA]" />
            <h3 className="text-sm font-semibold text-[#EDEDED]">
              Waiting Breakdown
            </h3>
          </div>
          <div className="mt-3 space-y-2 text-xs">
            <div className="flex items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5">
              <span className="text-[#A1A1AA]">Waiting for Slot</span>
              <span className="font-mono font-semibold tabular-nums text-[#38BDF8]" data-testid="waiting-slot-count">
                {waitingSlot}
              </span>
            </div>
            <div className="flex items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5">
              <span className="text-[#A1A1AA]">Waiting on Model</span>
              <span className="font-mono font-semibold tabular-nums text-[#FBBF24]" data-testid="waiting-model-count">
                {waitingModel}
              </span>
            </div>
            <div className="flex items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5">
              <span className="text-[#A1A1AA]">Verify Queue</span>
              <span className="font-mono font-semibold tabular-nums text-[#FBBF24]" data-testid="verify-queued-count">
                {verifyQueued}
              </span>
            </div>
            {waitingHuman > 0 && (
              <div className="flex items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5">
                <span className="text-[#A1A1AA]">Waiting on Human</span>
                <span className="font-mono font-semibold tabular-nums text-[#B4F224]">
                  {waitingHuman}
                </span>
              </div>
            )}
          </div>
        </section>
      </div>

      {/* 30-Day Telemetry Area Charts: Runs per day & Spend per day */}
      <div className="grid gap-4 lg:grid-cols-2">
        <AreaChart
          title="Runs per Day"
          subtitle="Last 30 days"
          summaryValue={`${chartData.totalRuns30d}`}
          series={chartData.runsPerDay}
          strokeColor="#38BDF8"
          valueFormatter={(v) => `${Math.round(v)}`}
        />
        <AreaChart
          title="Spend per Day"
          subtitle="Last 30 days (USD)"
          summaryValue={formatCostUSD(chartData.totalSpend30d)}
          series={chartData.spendPerDay}
          strokeColor="#34D399"
          valueFormatter={(v) => `$${v.toFixed(2)}`}
        />
      </div>

      {/* Bounded Runtime Knobs */}
      <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
          <div className="flex items-center gap-2">
            <SlidersHorizontal className="h-4 w-4 text-[#A1A1AA]" />
            <h3 className="text-sm font-semibold text-[#EDEDED]">
              Bounded Runtime Knobs
            </h3>
          </div>
          <span className="text-xs text-[#71717A]">
            Applied live and audited with operator actor_id
          </span>
        </div>

        {knobNotice && (
          <div className="mt-3 rounded-lg border border-[#34D399]/35 bg-[#34D399]/10 px-3 py-2 text-xs text-[#34D399]">
            {knobNotice}
          </div>
        )}

        <div className="mt-4 grid gap-4 md:grid-cols-2">
          {knobs.map((knob) => {
            const errMsg = knobErrors[knob.key];
            const busy = Boolean(knobBusy[knob.key]);
            const rawDraft = draftValues[knob.key] ?? String(knob.value);
            const numericDraft = Number(rawDraft);
            const sliderVal = Number.isFinite(numericDraft)
              ? Math.max(knob.min, Math.min(knob.max, numericDraft))
              : knob.value;

            return (
              <div
                key={knob.key}
                data-testid={`knob-card-${knob.key}`}
                className="rounded-xl border border-[#26262A] bg-[#0E0E10] p-4"
              >
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <h4 className="font-mono text-sm font-semibold text-[#EDEDED]">
                      {knob.key}
                    </h4>
                    <p className="mt-0.5 text-xs text-[#A1A1AA]">
                      {knob.description}
                    </p>
                  </div>
                  <span className="shrink-0 rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 font-mono text-[11px] tabular-nums text-[#71717A]">
                    bounds: {knob.min}..{knob.max}
                  </span>
                </div>

                <div className="mt-3 flex flex-wrap items-center gap-3">
                  <input
                    type="range"
                    aria-label={`${knob.key} slider`}
                    min={knob.min}
                    max={knob.max}
                    step={1}
                    disabled={!isOperator || busy}
                    value={sliderVal}
                    onChange={(e) => {
                      const val = e.target.value;
                      setDraftValues((prev) => ({ ...prev, [knob.key]: val }));
                      setKnobErrors((prev) => {
                        const next = { ...prev };
                        delete next[knob.key];
                        return next;
                      });
                    }}
                    className="h-1.5 min-w-[120px] flex-1 cursor-pointer accent-[#B4F224] disabled:cursor-not-allowed disabled:opacity-40"
                  />
                  <input
                    type="number"
                    aria-label={`${knob.key} value`}
                    min={knob.min}
                    max={knob.max}
                    step={1}
                    disabled={!isOperator || busy}
                    value={rawDraft}
                    onChange={(e) => {
                      const val = e.target.value;
                      setDraftValues((prev) => ({ ...prev, [knob.key]: val }));
                      setKnobErrors((prev) => {
                        const next = { ...prev };
                        delete next[knob.key];
                        return next;
                      });
                    }}
                    className="w-20 rounded-lg border border-[#26262A] bg-[#131316] px-2.5 py-1.5 font-mono text-sm tabular-nums text-[#EDEDED] focus:border-[#B4F224] focus:outline-none disabled:opacity-40"
                  />
                  <button
                    type="button"
                    disabled={!isOperator || busy}
                    onClick={() => void handleKnobApply(knob)}
                    className="rounded-lg bg-[#B4F224] px-3.5 py-1.5 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    {busy ? "Saving..." : "Apply"}
                  </button>
                </div>

                {errMsg && (
                  <p className="mt-2 text-xs text-[#F87171]">{errMsg}</p>
                )}

                <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-[#26262A] pt-2 font-mono text-[11px] tabular-nums text-[#71717A]">
                  <span>
                    default: {knob.default} · updated_by:{" "}
                    <span className="text-[#A1A1AA]">
                      {knob.updated_by || "default"}
                    </span>
                  </span>
                  <span>
                    {knob.updated_at
                      ? formatTimestamp(knob.updated_at)
                      : "not modified"}
                  </span>
                </div>
              </div>
            );
          })}
        </div>
      </section>
    </div>
  );
}

export default CapacityPage;
