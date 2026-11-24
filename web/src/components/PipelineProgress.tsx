import { Check, Pause, X } from "lucide-react";
import { Step } from "../api/client";

export const PIPELINE_STAGES = [
  { key: "spec", label: "Spec" },
  { key: "build", label: "Build" },
  { key: "verify", label: "Verify" },
  { key: "review", label: "Review" },
  { key: "release", label: "Release" },
] as const;

type StageState =
  | "completed"
  | "active"
  | "waiting"
  | "held"
  | "failed"
  | "pending";

function normalizeStageKey(raw?: string): string {
  const lower = (raw ?? "").trim().toLowerCase();
  if (lower === "code" || lower === "coder") return "build";
  if (lower === "plan" || lower === "planner") return "spec";
  if (lower === "reviewer") return "review";
  return lower;
}

function resolveStageStates(
  currentStep: string,
  runStatus: string,
  steps?: Step[]
): StageState[] {
  const normalizedCurrent = normalizeStageKey(currentStep);
  const currentIdx = PIPELINE_STAGES.findIndex(
    (s) => s.key === normalizedCurrent
  );

  return PIPELINE_STAGES.map((stage, idx) => {
    const matchedSteps = (steps ?? []).filter(
      (s) => normalizeStageKey(s.step_name) === stage.key
    );
    if (matchedSteps.length > 0) {
      const latest = matchedSteps[matchedSteps.length - 1];
      if (latest.status === "completed" || latest.status === "done") {
        return "completed";
      }
      if (latest.status === "waiting_human") {
        return "waiting";
      }
      if (latest.status === "waiting_quota") {
        return "held";
      }
      if (latest.status === "failed") {
        return "failed";
      }
      if (latest.status === "running") {
        return "active";
      }
    }

    if (
      runStatus === "merged" ||
      runStatus === "done" ||
      runStatus === "completed"
    ) {
      return "completed";
    }

    if (runStatus === "held_for_human") {
      if (idx < PIPELINE_STAGES.length - 1) {
        return "completed";
      }
      return "held";
    }

    if (currentIdx === -1) {
      return "pending";
    }

    if (idx < currentIdx) {
      return "completed";
    }

    if (idx === currentIdx) {
      if (runStatus === "waiting_human") return "waiting";
      if (runStatus === "waiting_quota" || runStatus === "preempted") {
        return "held";
      }
      if (runStatus === "failed") return "failed";
      if (runStatus === "running") return "active";
      if (runStatus === "cancelled") return "pending";
      return "active";
    }

    return "pending";
  });
}

function stagePillClasses(state: StageState): string {
  switch (state) {
    case "completed":
      return "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]";
    case "active":
      return "border-[#38BDF8]/40 bg-[#38BDF8]/12 text-[#38BDF8]";
    case "waiting":
      return "border-[#B4F224]/50 bg-[#B4F224]/15 text-[#B4F224]";
    case "held":
      return "border-[#FBBF24]/35 bg-[#FBBF24]/10 text-[#FBBF24]";
    case "failed":
      return "border-[#F87171]/40 bg-[#F87171]/10 text-[#F87171]";
    case "pending":
    default:
      return "border-[#26262A] bg-[#0E0E10] text-[#52525B]";
  }
}

export interface PipelineProgressProps {
  currentStep: string;
  runStatus: string;
  steps?: Step[];
  variant?: "compact" | "detailed";
}

export function PipelineProgress({
  currentStep,
  runStatus,
  steps,
  variant = "compact",
}: PipelineProgressProps) {
  const states = resolveStageStates(currentStep, runStatus, steps);

  if (variant === "detailed") {
    return (
      <div
        aria-label="5-stage pipeline progress"
        className="flex flex-wrap items-center gap-1.5"
      >
        {PIPELINE_STAGES.map((stage, idx) => {
          const state = states[idx];
          return (
            <div key={stage.key} className="flex items-center gap-1.5">
              <span
                className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 font-mono text-[11px] font-medium ${stagePillClasses(state)}`}
              >
                {state === "completed" && <Check className="h-3 w-3" />}
                {state === "failed" && <X className="h-3 w-3" />}
                {state === "waiting" && (
                  <span className="h-1.5 w-1.5 rounded-full bg-[#B4F224]" />
                )}
                {state === "active" && (
                  <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-[#38BDF8]" />
                )}
                {state === "held" && <Pause className="h-3 w-3" />}
                <span>{stage.label}</span>
              </span>
              {idx < PIPELINE_STAGES.length - 1 && (
                <span className="text-[11px] text-[#52525B]" aria-hidden="true">
                  →
                </span>
              )}
            </div>
          );
        })}
      </div>
    );
  }

  return (
    <div
      aria-label="Pipeline stages"
      className="inline-flex flex-wrap items-center gap-1"
    >
      {PIPELINE_STAGES.map((stage, idx) => {
        const state = states[idx];
        return (
          <div key={stage.key} className="inline-flex items-center gap-1">
            <span
              title={`${stage.label}: ${state}`}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] leading-none ${stagePillClasses(state)}`}
            >
              {state === "active" && (
                <span className="h-1 w-1 animate-pulse rounded-full bg-[#38BDF8]" />
              )}
              {state === "waiting" && (
                <span className="h-1 w-1 rounded-full bg-[#B4F224]" />
              )}
              <span>{stage.label}</span>
            </span>
            {idx < PIPELINE_STAGES.length - 1 && (
              <span className="text-[10px] text-[#3F3F46]" aria-hidden="true">
                →
              </span>
            )}
          </div>
        );
      })}
    </div>
  );
}
