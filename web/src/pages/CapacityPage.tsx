import { useCallback, useEffect, useState } from "react";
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
  KnobState,
  Principal,
  fetchCapacity,
  fetchKnobs,
  fetchMe,
  pauseQueue,
  resumeQueue,
  updateKnob,
} from "../api/client";
import { formatTimestamp } from "../utils/format";

export interface CapacityPageProps {
  principal?: Principal | null;
  refreshTrigger?: number;
  pollIntervalMs?: number;
  onCapacityChanged?: () => void;
}

const DEFAULT_CAPACITY_POLL_MS = 3000;

export function CapacityPage({
  principal: propPrincipal,
  refreshTrigger = 0,
  pollIntervalMs = DEFAULT_CAPACITY_POLL_MS,
  onCapacityChanged,
}: CapacityPageProps) {
  const [resolvedPrincipal, setResolvedPrincipal] = useState<Principal | null>(
    propPrincipal ?? null
  );
  const [capacity, setCapacity] = useState<CapacityResponse | null>(null);
  const [knobs, setKnobs] = useState<KnobState[]>([]);
  const [draftValues, setDraftValues] = useState<Record<string, string>>({});
  const [knobErrors, setKnobErrors] = useState<Record<string, string>>({});
  const [knobBusy, setKnobBusy] = useState<Record<string, boolean>>({});
  const [knobNotice, setKnobNotice] = useState<string | null>(null);

  const [queueBusy, setQueueBusy] = useState(false);
  const [queueError, setQueueError] = useState<string | null>(null);

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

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
      const [capRes, knobsRes] = await Promise.all([fetchCapacity(), fetchKnobs()]);
      setCapacity(capRes);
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
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load capacity state");
    } finally {
      setLoading(false);
    }
  }, []);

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

  const isOperator = resolvedPrincipal?.role === "operator";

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
      setKnobs((prev) => prev.map((k) => (k.key === updated.key ? updated : k)));
      setDraftValues((prev) => ({ ...prev, [updated.key]: String(updated.value) }));
      setKnobNotice(`Updated ${updated.key} to ${updated.value}.`);
      await loadState();
      onCapacityChanged?.();
    } catch (err) {
      setKnobErrors((prev) => ({
        ...prev,
        [knob.key]: err instanceof APIError ? err.message : "Failed to update knob",
      }));
    } finally {
      setKnobBusy((prev) => ({ ...prev, [knob.key]: false }));
    }
  };

  if (loading) {
    return (
      <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-6 text-sm text-slate-400">
        Loading capacity & runtime knobs...
      </div>
    );
  }

  if (error || !capacity) {
    return (
      <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm text-rose-200">
        {error || "Capacity data unavailable."}
      </div>
    );
  }

  const admissionBadge = capacity.queue_paused
    ? {
        label: "Paused",
        classes: "border-amber-500/40 bg-amber-500/10 text-amber-300",
      }
    : capacity.preemption.preempted
      ? {
          label: "Preempted",
          classes: "border-rose-500/40 bg-rose-500/10 text-rose-300",
        }
      : {
          label: "Admitting",
          classes: "border-emerald-500/40 bg-emerald-500/10 text-emerald-300",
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
      {/* Host & Preemption Snapshot */}
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Admission Status
          </div>
          <div className="mt-2">
            <span
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium ${admissionBadge.classes}`}
            >
              {capacity.preemption.preempted ? (
                <ShieldAlert className="h-3.5 w-3.5" />
              ) : (
                <Activity className="h-3.5 w-3.5" />
              )}
              <span>{admissionBadge.label}</span>
            </span>
          </div>
          {capacity.preemption.reason && (
            <p className="mt-1.5 text-xs text-rose-300">
              {capacity.preemption.reason}
            </p>
          )}
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Host Load / CPU Ratio
          </div>
          <div className="mt-1.5 font-mono text-2xl font-semibold text-slate-100">
            {(capacity.preemption.load_avg_ratio * 100).toFixed(0)}%
          </div>
          <div className="mt-0.5 font-mono text-[11px] text-slate-400">
            ratio: {capacity.preemption.load_avg_ratio.toFixed(2)} · streak:{" "}
            {capacity.preemption.healthy_streak}
          </div>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Available Host RAM
          </div>
          <div className="mt-1.5 font-mono text-2xl font-semibold text-cyan-300">
            {capacity.preemption.free_mem_mb} MB
          </div>
          <div className="mt-0.5 font-mono text-[11px] text-slate-400">
            CI runner:{" "}
            {capacity.preemption.active_ci_process ||
              capacity.preemption.active_lock_file ||
              "Idle"}
          </div>
        </div>

        <div className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-4">
          <div className="text-xs uppercase tracking-wider text-slate-400">
            Tenant Sandbox Caps
          </div>
          <div className="mt-1.5 font-mono text-sm font-semibold text-slate-100">
            {capacity.tenant_caps.cpu_limit} CPU · {capacity.tenant_caps.memory_limit} RAM
          </div>
          <div className="mt-1 font-mono text-[11px] text-slate-400">
            backend: {sandboxBackend} · io_weight: {capacity.tenant_caps.io_weight}
          </div>
        </div>
      </div>

      {/* Two-Tier Concurrency & Wait Breakdown */}
      <div className="grid gap-4 lg:grid-cols-3" data-testid="two-tier-capacity">
        <section
          className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5"
          data-testid="light-tier-card"
        >
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Layers className="h-4 w-4 text-cyan-400" />
              <h3 className="text-sm font-semibold text-slate-100">
                Light Tier · Agent Slots
              </h3>
            </div>
            <span className="font-mono text-sm font-semibold text-cyan-300">
              {agentActive} / {agentLimit}
            </span>
          </div>
          <p className="mt-1.5 text-xs text-slate-400">
            Runs in progress (planning, coding, reviewing — LLM-bound).
          </p>
          <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              className="h-full rounded-full bg-cyan-500 transition-all"
              style={{ width: `${agentPct}%` }}
            />
          </div>
        </section>

        <section
          className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5"
          data-testid="heavy-tier-card"
        >
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Wrench className="h-4 w-4 text-amber-400" />
              <h3 className="text-sm font-semibold text-slate-100">
                Heavy Tier · Verify Slots
              </h3>
            </div>
            <span className="font-mono text-sm font-semibold text-amber-300">
              {verifyActive} / {verifyLimit}
            </span>
          </div>
          <p className="mt-1.5 text-xs text-slate-400">
            Build, test, and lint executions (CPU/RAM-bound).
          </p>
          <div className="mt-3 h-2 w-full overflow-hidden rounded-full bg-slate-800">
            <div
              className="h-full rounded-full bg-amber-500 transition-all"
              style={{ width: `${verifyPct}%` }}
            />
          </div>
          <div className="mt-2.5 flex flex-col gap-1 font-mono text-[11px] text-slate-400">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span>
                verify queue:{" "}
                <strong className={verifyQueued > 0 ? "text-amber-300" : "text-slate-300"}>
                  {verifyQueued} queued
                </strong>
              </span>
              {(capacity.verify_active_run_ids ?? []).length > 0 && (
                <span className="truncate text-slate-300">
                  active: {capacity.verify_active_run_ids!.join(", ")}
                </span>
              )}
            </div>
            {(capacity.verify_queued_run_ids ?? []).length > 0 && (
              <span className="truncate text-amber-200" data-testid="verify-queued-run-ids">
                queued: {capacity.verify_queued_run_ids!.join(", ")}
              </span>
            )}
          </div>
        </section>

        <section
          className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5"
          data-testid="waiting-breakdown-card"
        >
          <div className="flex items-center gap-2">
            <Clock className="h-4 w-4 text-indigo-400" />
            <h3 className="text-sm font-semibold text-slate-100">
              Waiting Breakdown
            </h3>
          </div>
          <div className="mt-3 space-y-2 text-xs">
            <div className="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950/60 px-3 py-1.5">
              <span className="text-slate-300">Waiting for Slot</span>
              <span className="font-mono font-semibold text-cyan-300" data-testid="waiting-slot-count">
                {waitingSlot}
              </span>
            </div>
            <div className="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950/60 px-3 py-1.5">
              <span className="text-slate-300">Waiting on Model</span>
              <span className="font-mono font-semibold text-amber-300" data-testid="waiting-model-count">
                {waitingModel}
              </span>
            </div>
            <div className="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950/60 px-3 py-1.5">
              <span className="text-slate-300">Verify Queue</span>
              <span className="font-mono font-semibold text-amber-200" data-testid="verify-queued-count">
                {verifyQueued}
              </span>
            </div>
            {waitingHuman > 0 && (
              <div className="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950/60 px-3 py-1.5">
                <span className="text-slate-300">Waiting on Human</span>
                <span className="font-mono font-semibold text-slate-200">
                  {waitingHuman}
                </span>
              </div>
            )}
          </div>
        </section>
      </div>

      {/* Queue Controls & Active Sandboxes */}
      <div className="grid gap-6 lg:grid-cols-2">
        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex items-center gap-2 border-b border-slate-800/80 pb-3">
            <Cpu className="h-4 w-4 text-cyan-400" />
            <h3 className="text-sm font-semibold text-slate-100">Queue Controls</h3>
          </div>
          <p className="mt-3 text-xs text-slate-400">
            Pause or resume new sandbox admissions without disrupting in-flight steps.
          </p>
          <div className="mt-4 flex flex-wrap gap-2.5">
            <button
              type="button"
              disabled={!isOperator || queueBusy || capacity.queue_paused}
              onClick={() => void handleQueueToggle(true)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3.5 py-2 text-xs font-semibold text-amber-200 hover:bg-amber-500/20 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <PauseCircle className="h-3.5 w-3.5" />
              <span>Pause Queue</span>
            </button>
            <button
              type="button"
              disabled={!isOperator || queueBusy || !capacity.queue_paused}
              onClick={() => void handleQueueToggle(false)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3.5 py-2 text-xs font-semibold text-emerald-200 hover:bg-emerald-500/20 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <PlayCircle className="h-3.5 w-3.5" />
              <span>Resume Queue</span>
            </button>
          </div>
          {!isOperator && (
            <p className="mt-2.5 text-[11px] text-amber-300">
              Operator role required for queue controls.
            </p>
          )}
          {queueError && (
            <div className="mt-3 rounded border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
              {queueError}
            </div>
          )}
        </section>

        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex items-center justify-between border-b border-slate-800/80 pb-3">
            <h3 className="text-sm font-semibold text-slate-100">Active Run IDs</h3>
            <span className="font-mono text-xs text-cyan-300">
              {capacity.active_runs} active
            </span>
          </div>
          {(capacity.active_run_ids ?? []).length === 0 ? (
            <p className="mt-4 text-xs text-slate-400">
              No active sandboxes currently running.
            </p>
          ) : (
            <ul className="mt-3 flex flex-wrap gap-2">
              {capacity.active_run_ids.map((id) => (
                <li
                  key={id}
                  className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-xs text-cyan-200"
                >
                  {id}
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      {/* Bounded Runtime Knobs */}
      <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
          <div className="flex items-center gap-2">
            <SlidersHorizontal className="h-4 w-4 text-cyan-400" />
            <h3 className="text-sm font-semibold text-slate-100">
              Bounded Runtime Knobs
            </h3>
          </div>
          <span className="text-xs text-slate-400">
            Applied live and audited with operator actor_id
          </span>
        </div>

        {knobNotice && (
          <div className="mt-3 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-200">
            {knobNotice}
          </div>
        )}

        <div className="mt-4 grid gap-4 md:grid-cols-2">
          {knobs.map((knob) => {
            const errMsg = knobErrors[knob.key];
            const busy = Boolean(knobBusy[knob.key]);
            return (
              <div
                key={knob.key}
                data-testid={`knob-card-${knob.key}`}
                className="rounded-xl border border-slate-800 bg-slate-950/60 p-4"
              >
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <h4 className="font-mono text-sm font-semibold text-slate-100">
                      {knob.key}
                    </h4>
                    <p className="mt-0.5 text-xs text-slate-400">
                      {knob.description}
                    </p>
                  </div>
                  <span className="rounded bg-slate-800 px-2 py-0.5 font-mono text-[11px] text-slate-300">
                    bounds: {knob.min}..{knob.max}
                  </span>
                </div>

                <div className="mt-3 flex items-center gap-2">
                  <input
                    type="number"
                    aria-label={`${knob.key} value`}
                    min={knob.min}
                    max={knob.max}
                    step={1}
                    disabled={!isOperator || busy}
                    value={draftValues[knob.key] ?? String(knob.value)}
                    onChange={(e) => {
                      const val = e.target.value;
                      setDraftValues((prev) => ({ ...prev, [knob.key]: val }));
                      setKnobErrors((prev) => {
                        const next = { ...prev };
                        delete next[knob.key];
                        return next;
                      });
                    }}
                    className="w-28 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-sm text-slate-100 focus:border-cyan-500 focus:outline-none disabled:opacity-40"
                  />
                  <button
                    type="button"
                    disabled={!isOperator || busy}
                    onClick={() => void handleKnobApply(knob)}
                    className="rounded-lg bg-cyan-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-cyan-500 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    {busy ? "Saving..." : "Apply"}
                  </button>
                  <span className="font-mono text-xs text-slate-400">
                    default: {knob.default}
                  </span>
                </div>

                {errMsg && (
                  <p className="mt-2 text-xs text-rose-300">{errMsg}</p>
                )}

                <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-slate-800/80 pt-2 text-[11px] text-slate-500">
                  <span>
                    updated_by:{" "}
                    <code className="font-mono text-slate-300">
                      {knob.updated_by || "default"}
                    </code>
                  </span>
                  <span className="font-mono">
                    {knob.updated_at ? formatTimestamp(knob.updated_at) : "not modified"}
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
