import { FormEvent, useCallback, useEffect, useState } from "react";
import {
  AlertTriangle,
  Bot,
  CheckCircle2,
  Cpu,
  History,
  KeyRound,
  Lock,
  PauseCircle,
  PlayCircle,
  Plug,
  Plus,
  RotateCcw,
  Save,
  ShieldAlert,
  Sliders,
  SlidersHorizontal,
  Terminal,
  Trash2,
} from "lucide-react";
import {
  APIError,
  CapacityResponse,
  ChatConfig,
  ConfigResponse,
  ConfigUpdatePayload,
  FactoryConfig,
  HarnessCapability,
  KnobState,
  ModelTier,
  PluginDecl,
  Principal,
  RoleConfig,
  VerifyCustomCheck,
  fetchCapabilities,
  fetchCapacity,
  fetchConfig,
  fetchKnobs,
  pauseQueue,
  resumeQueue,
  updateConfig,
  updateKnob,
} from "../api/client";
import { SecurityKeysPanel } from "../components/SecurityKeysPanel";

const HARNESS_OPTIONS: Array<{ value: string; label: string }> = [
  { value: "claude-code", label: "Claude Code (claude-code)" },
  { value: "codex", label: "Codex (codex)" },
  { value: "opencode", label: "OpenCode (opencode)" },
  { value: "antigravity", label: "Antigravity (antigravity)" },
  { value: "cursor", label: "Cursor (cursor)" },
  { value: "pi", label: "Pi (pi)" },
];

const MODEL_PRESETS = [
  "claude-sonnet-4-6",
  "claude-opus-4-6",
  "claude-haiku-4-5",
  "gpt-5.3-codex",
  "gpt-5.4",
  "o3",
  "deepseek-reasoner",
  "gemini-2.5-pro",
  "gemini-2.5-flash",
  "cursor-fast",
] as const;

const REASONING_EFFORT_OPTIONS: Array<{ value: string; label: string }> = [
  { value: "", label: "default" },
  { value: "low", label: "low" },
  { value: "medium", label: "medium" },
  { value: "high", label: "high" },
];

function supportsReasoningEffort(harness?: string): boolean {
  return harness === "codex" || harness === "claude-code";
}

const MERGE_METHOD_OPTIONS = ["squash", "merge", "rebase"] as const;

type EditableAgentRoleKey = "planner" | "coder" | "reviewer";

interface PluginDraft {
  name: string;
  source: string;
  configText: string;
}

interface ConfigDraft {
  api_version: string;
  project: FactoryConfig["project"];
  sandbox: Omit<FactoryConfig["sandbox"], "step_timeout"> & {
    step_timeout: string;
  };
  verify: {
    build: string;
    test: string;
    lint: string;
    custom: VerifyCustomCheck[];
  };
  crew: {
    max_rounds_per_tier: number;
    planner: RoleConfig & { harness_args?: string[] };
    coder: RoleConfig & { harness_args?: string[] };
    reviewer: RoleConfig & { harness_args?: string[] };
    release: RoleConfig;
  };
  retro: FactoryConfig["retro"] & {
    reasoning_effort?: string;
    harness_args?: string[];
  };
  chat: ChatConfig;
  preemption: Omit<
    FactoryConfig["preemption"],
    "poll_interval" | "ci_process_patterns" | "ci_lock_files"
  > & {
    poll_interval: string;
    ci_process_patterns_text: string;
    ci_lock_files_text: string;
  };
  plugins: PluginDraft[];
}

function formatDurationForInput(value: number | string | undefined): string {
  if (value === undefined || value === null) {
    return "";
  }
  if (typeof value === "string") {
    return value;
  }
  if (!Number.isFinite(value) || value <= 0) {
    return "0s";
  }
  const nsPerMs = 1_000_000;
  const nsPerSec = 1_000_000_000;
  const nsPerMin = 60 * nsPerSec;
  const nsPerHour = 60 * nsPerMin;

  let rem = Math.trunc(value);
  let out = "";
  if (rem >= nsPerHour) {
    const h = Math.floor(rem / nsPerHour);
    out += `${h}h`;
    rem %= nsPerHour;
  }
  if (rem >= nsPerMin) {
    const m = Math.floor(rem / nsPerMin);
    out += `${m}m`;
    rem %= nsPerMin;
  }
  if (rem >= nsPerSec) {
    const s = Math.floor(rem / nsPerSec);
    out += `${s}s`;
    rem %= nsPerSec;
  }
  if (rem >= nsPerMs) {
    const ms = Math.floor(rem / nsPerMs);
    out += `${ms}ms`;
    rem %= nsPerMs;
  }
  if (out === "") {
    return `${rem}ns`;
  }
  return out;
}

function cloneRole(role: RoleConfig): RoleConfig {
  return {
    ...role,
    tiers: (role.tiers ?? []).map((t) => ({ ...t })),
  };
}

function configToDraft(cfg: FactoryConfig): ConfigDraft {
  return {
    api_version: cfg.api_version || "v1",
    project: { ...cfg.project },
    sandbox: {
      backend: cfg.sandbox.backend || "docker",
      devcontainer_dir: cfg.sandbox.devcontainer_dir ?? "",
      image: cfg.sandbox.image ?? "",
      cpu_limit: cfg.sandbox.cpu_limit ?? "",
      memory_limit: cfg.sandbox.memory_limit ?? "",
      io_weight: cfg.sandbox.io_weight ?? 100,
      work_dir: cfg.sandbox.work_dir ?? "",
      step_timeout: formatDurationForInput(cfg.sandbox.step_timeout),
      oauth_mount_path: cfg.sandbox.oauth_mount_path ?? "",
    },
    verify: {
      build: cfg.verify.build ?? "",
      test: cfg.verify.test ?? "",
      lint: cfg.verify.lint ?? "",
      custom: (cfg.verify.custom ?? []).map((c) => ({ ...c })),
    },
    crew: {
      max_rounds_per_tier: cfg.crew.max_rounds_per_tier ?? 2,
      planner: cloneRole(cfg.crew.planner),
      coder: cloneRole(cfg.crew.coder),
      reviewer: cloneRole(cfg.crew.reviewer),
      release: cloneRole(cfg.crew.release),
    },
    retro: { ...cfg.retro },
    chat: {
      enabled: cfg.chat?.enabled ?? true,
      plugin: cfg.chat?.plugin ?? "",
      harness: cfg.chat?.harness ?? "",
      model: cfg.chat?.model ?? "",
      reasoning_effort: cfg.chat?.reasoning_effort ?? "",
      harness_args: cfg.chat?.harness_args ?? [],
    },
    preemption: {
      enabled: Boolean(cfg.preemption.enabled),
      poll_interval: formatDurationForInput(cfg.preemption.poll_interval),
      max_load_avg_ratio: cfg.preemption.max_load_avg_ratio ?? 1.75,
      min_free_mem_mb: cfg.preemption.min_free_mem_mb ?? 1024,
      ci_process_patterns_text: (cfg.preemption.ci_process_patterns ?? []).join(
        "\n"
      ),
      ci_lock_files_text: (cfg.preemption.ci_lock_files ?? []).join("\n"),
    },
    plugins: (cfg.plugins ?? []).map((p) => ({
      name: p.name ?? "",
      source: p.source ?? "",
      configText:
        p.config && Object.keys(p.config).length > 0
          ? JSON.stringify(p.config, null, 2)
          : "",
    })),
  };
}

function splitLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter((s) => s.length > 0);
}

function draftToPayload(draft: ConfigDraft): {
  payload?: ConfigUpdatePayload;
  error?: string;
} {
  const plugins: PluginDecl[] = [];
  for (let i = 0; i < draft.plugins.length; i++) {
    const p = draft.plugins[i];
    let parsedConfig: Record<string, unknown> | undefined;
    const trimmed = p.configText.trim();
    if (trimmed !== "") {
      try {
        const val: unknown = JSON.parse(trimmed);
        if (val === null || typeof val !== "object" || Array.isArray(val)) {
          return {
            error: `plugins[${i}] (${p.name || "unnamed"}): config must be a JSON object`,
          };
        }
        parsedConfig = val as Record<string, unknown>;
      } catch (err) {
        return {
          error: `plugins[${i}] (${p.name || "unnamed"}): invalid JSON config (${
            err instanceof Error ? err.message : "parse error"
          })`,
        };
      }
    }
    plugins.push({
      name: p.name.trim(),
      source: p.source.trim(),
      ...(parsedConfig ? { config: parsedConfig } : {}),
    });
  }

  const normalizeRole = (
    role: RoleConfig & { harness_args?: string[] }
  ): RoleConfig => ({
    plugin: role.plugin.trim(),
    ...(role.harness ? { harness: role.harness.trim() } : {}),
    ...(role.harness_args && role.harness_args.length > 0
      ? { harness_args: role.harness_args }
      : {}),
    ...(role.tiers
      ? {
          tiers: role.tiers.map((t) => {
            const tierWithEffort = t as ModelTier & {
              reasoning_effort?: string;
            };
            return {
              model: t.model.trim(),
              ...(t.harness?.trim() ? { harness: t.harness.trim() } : {}),
              ...(tierWithEffort.reasoning_effort?.trim()
                ? { reasoning_effort: tierWithEffort.reasoning_effort.trim() }
                : {}),
            };
          }),
        }
      : {}),
  });

  // Intentionally omit risk_policy — it is strictly read-only on the host.
  const payload: ConfigUpdatePayload = {
    api_version: draft.api_version,
    project: {
      name: draft.project.name.trim(),
      repo: draft.project.repo.trim(),
      default_branch: draft.project.default_branch.trim(),
      branch_prefix: draft.project.branch_prefix.trim(),
      trigger_label: draft.project.trigger_label.trim(),
      waiting_label: draft.project.waiting_label.trim(),
      risky_label: draft.project.risky_label.trim(),
    },
    sandbox: {
      ...(draft.sandbox.backend?.trim()
        ? { backend: draft.sandbox.backend.trim() }
        : {}),
      devcontainer_dir: draft.sandbox.devcontainer_dir.trim(),
      ...(draft.sandbox.image?.trim()
        ? { image: draft.sandbox.image.trim() }
        : {}),
      cpu_limit: draft.sandbox.cpu_limit.trim(),
      memory_limit: draft.sandbox.memory_limit.trim(),
      io_weight: Number(draft.sandbox.io_weight),
      work_dir: draft.sandbox.work_dir.trim(),
      step_timeout: draft.sandbox.step_timeout.trim(),
      ...(draft.sandbox.oauth_mount_path?.trim()
        ? { oauth_mount_path: draft.sandbox.oauth_mount_path.trim() }
        : {}),
    },
    verify: {
      ...(draft.verify.build.trim()
        ? { build: draft.verify.build.trim() }
        : {}),
      test: draft.verify.test.trim(),
      lint: draft.verify.lint.trim(),
      ...(draft.verify.custom.length > 0
        ? {
            custom: draft.verify.custom.map((c) => ({
              name: c.name.trim(),
              command: c.command.trim(),
            })),
          }
        : {}),
    },
    crew: {
      max_rounds_per_tier: Number(draft.crew.max_rounds_per_tier),
      planner: normalizeRole(draft.crew.planner),
      coder: normalizeRole(draft.crew.coder),
      reviewer: normalizeRole(draft.crew.reviewer),
      release: {
        plugin: draft.crew.release.plugin.trim(),
        auto_merge: Boolean(draft.crew.release.auto_merge),
        merge_method: draft.crew.release.merge_method || "squash",
      },
    },
    retro: {
      enabled: Boolean(draft.retro.enabled),
      plugin: draft.retro.plugin.trim(),
      harness: draft.retro.harness.trim(),
      model: draft.retro.model.trim(),
      ...(draft.retro.reasoning_effort?.trim()
        ? { reasoning_effort: draft.retro.reasoning_effort.trim() }
        : {}),
      ...(draft.retro.harness_args && draft.retro.harness_args.length > 0
        ? { harness_args: draft.retro.harness_args }
        : {}),
      scan_cron: draft.retro.scan_cron.trim(),
      pr_cron: draft.retro.pr_cron.trim(),
      max_prs_per_week: Number(draft.retro.max_prs_per_week),
      min_occurrences: Number(draft.retro.min_occurrences),
      core_repo: draft.retro.core_repo.trim(),
    } as FactoryConfig["retro"],
    chat: {
      enabled: Boolean(draft.chat.enabled ?? true),
      ...(draft.chat.plugin?.trim() ? { plugin: draft.chat.plugin.trim() } : {}),
      ...(draft.chat.harness?.trim() ? { harness: draft.chat.harness.trim() } : {}),
      ...(draft.chat.model?.trim() ? { model: draft.chat.model.trim() } : {}),
      ...(draft.chat.reasoning_effort?.trim()
        ? { reasoning_effort: draft.chat.reasoning_effort.trim() }
        : {}),
      ...(draft.chat.harness_args && draft.chat.harness_args.length > 0
        ? { harness_args: draft.chat.harness_args }
        : {}),
    },
    preemption: {
      enabled: Boolean(draft.preemption.enabled),
      poll_interval: draft.preemption.poll_interval.trim(),
      max_load_avg_ratio: Number(draft.preemption.max_load_avg_ratio),
      min_free_mem_mb: Number(draft.preemption.min_free_mem_mb),
      ci_process_patterns: splitLines(
        draft.preemption.ci_process_patterns_text
      ),
      ci_lock_files: splitLines(draft.preemption.ci_lock_files_text),
    },
    plugins,
  };

  return { payload };
}

function ApplyBadge({
  kind,
}: {
  kind: "immediate" | "mixed" | "restart" | "readonly";
}) {
  switch (kind) {
    case "immediate":
      return (
        <span className="rounded-full border border-[#34D399]/30 bg-[#34D399]/10 px-2.5 py-0.5 font-mono text-[11px] font-medium text-[#34D399]">
          Applies to new runs immediately
        </span>
      );
    case "mixed":
      return (
        <span className="rounded-full border border-[#38BDF8]/30 bg-[#38BDF8]/10 px-2.5 py-0.5 font-mono text-[11px] font-medium text-[#38BDF8]">
          Applies to new runs (some fields need restart)
        </span>
      );
    case "restart":
      return (
        <span className="rounded-full border border-[#FBBF24]/30 bg-[#FBBF24]/10 px-2.5 py-0.5 font-mono text-[11px] font-medium text-[#FBBF24]">
          Requires core restart
        </span>
      );
    case "readonly":
      return (
        <span className="inline-flex items-center gap-1 rounded-full border border-[#FBBF24]/40 bg-[#FBBF24]/10 px-2.5 py-0.5 font-mono text-[11px] font-semibold text-[#FBBF24]">
          <Lock className="h-3 w-3" />
          Read-only — edit on host
        </span>
      );
  }
}

const inputClasses =
  "mt-1 w-full rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 font-mono text-xs text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none disabled:cursor-not-allowed disabled:opacity-50";

const labelClasses = "block text-xs font-medium text-[#A1A1AA]";

function ModelSelectField({
  id,
  label,
  value,
  models,
  disabled,
  customMode,
  onToggleCustom,
  onChange,
}: {
  id: string;
  label: string;
  value: string;
  models?: string[];
  disabled: boolean;
  customMode: boolean;
  onToggleCustom: (enabled: boolean) => void;
  onChange: (next: string) => void;
}) {
  const baseModels = models && models.length > 0 ? models : [...MODEL_PRESETS];
  const inPresets = baseModels.includes(value);
  const options = inPresets || value === "" ? baseModels : [value, ...baseModels];

  return (
    <div>
      <label htmlFor={id} className="block text-[11px] text-[#A1A1AA]">
        {label}
      </label>
      <select
        id={id}
        disabled={disabled}
        value={customMode ? "__custom__" : value}
        onChange={(e) => {
          const picked = e.target.value;
          if (picked === "__custom__") {
            onToggleCustom(true);
          } else {
            onToggleCustom(false);
            onChange(picked);
          }
        }}
        className={inputClasses}
      >
        {value === "" && <option value="">Select model...</option>}
        {options.map((m) => (
          <option key={m} value={m}>
            {m}
          </option>
        ))}
        <option value="__custom__">Custom model...</option>
      </select>
      {customMode && (
        <input
          type="text"
          aria-label={`${label} custom input`}
          disabled={disabled}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          placeholder="Enter custom model identifier"
          className={`${inputClasses} mt-1.5`}
        />
      )}
    </div>
  );
}

export interface CrewConfigPageProps {
  principal?: Principal | null;
  view?: "all" | "crew" | "settings";
  onConfigUpdated?: () => void;
  onCapacityChanged?: () => void;
}

export function CrewConfigPage({
  principal,
  view = "all",
  onConfigUpdated,
  onCapacityChanged,
}: CrewConfigPageProps) {
  const [data, setData] = useState<ConfigResponse | null>(null);
  const [draft, setDraft] = useState<ConfigDraft | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [saveSuccess, setSaveSuccess] = useState<{
    changedSections: string[];
    restartRequired: string[];
  } | null>(null);

  const [customModelFields, setCustomModelFields] = useState<
    Record<string, boolean>
  >({});

  // Runtime knobs & queue pause state for Crew view
  const [knobs, setKnobs] = useState<KnobState[]>([]);
  const [knobDrafts, setKnobDrafts] = useState<Record<string, number>>({});
  const [knobBusy, setKnobBusy] = useState<Record<string, boolean>>({});
  const [knobFeedback, setKnobFeedback] = useState<string | null>(null);
  const [knobError, setKnobError] = useState<string | null>(null);
  const [capacity, setCapacity] = useState<CapacityResponse | null>(null);
  const [capabilities, setCapabilities] = useState<HarnessCapability[] | null>(
    null
  );
  const [queueBusy, setQueueBusy] = useState(false);
  const [showConfigDetails, setShowConfigDetails] = useState(false);
  const [crewTab, setCrewTab] = useState<
    "core" | "release_retro" | "capacity" | "all"
  >("core");

  const loadRuntimeKnobs = useCallback(async () => {
    const [knobsRes, capRes] = await Promise.allSettled([
      fetchKnobs(),
      fetchCapacity(),
    ]);
    if (knobsRes.status === "fulfilled") {
      const list = knobsRes.value.knobs ?? [];
      setKnobs(list);
      setKnobDrafts((prev) => {
        const next: Record<string, number> = {};
        for (const k of list) {
          next[k.key] = prev[k.key] ?? k.value;
        }
        return next;
      });
    }
    if (capRes.status === "fulfilled") {
      setCapacity(capRes.value);
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    fetchConfig()
      .then((res) => {
        if (!cancelled) {
          setData(res);
          setDraft(res.config ? configToDraft(res.config) : null);
          setLoadError(null);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setLoadError(
            err instanceof Error ? err.message : "Failed to load active config"
          );
        }
      })
      .finally(() => {
        if (!cancelled) {
          setLoading(false);
        }
      });

    void loadRuntimeKnobs();
    fetchCapabilities()
      .then((res) => {
        if (!cancelled && Array.isArray(res.harnesses)) {
          setCapabilities(res.harnesses);
        }
      })
      .catch(() => {
        // Fallback to static presets when /api/v1/capabilities is unavailable.
      });

    return () => {
      cancelled = true;
    };
  }, [loadRuntimeKnobs]);

  if (loading) {
    return (
      <div className="rounded-xl border border-[#26262A] bg-[#131316] p-6 font-mono text-xs text-[#71717A]">
        Loading active configuration...
      </div>
    );
  }

  if (loadError) {
    return (
      <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 p-6 text-xs text-[#F87171]">
        {loadError}
      </div>
    );
  }

  const cfg = data?.config ?? null;
  const lock = data?.lock ?? null;
  const ports = data?.ports ?? null;
  const gitSigning =
    data?.git_signing ??
    (cfg?.git?.signing
      ? {
          enabled: Boolean(cfg.git.signing.enabled),
          method: cfg.git.signing.method,
          sign_tags: cfg.git.signing.sign_tags ?? true,
          key_configured: false,
        }
      : null);
  const serverReadOnly = Boolean(data?.read_only);
  const isViewerOnly =
    principal !== undefined &&
    principal !== null &&
    principal.role !== "operator" &&
    principal.role !== "admin";
  const canEdit = !serverReadOnly && !isViewerOnly;
  const isOperator =
    principal === undefined ||
    principal === null ||
    principal.role === "operator" ||
    principal.role === "admin";

  const showCrew = view === "all" || view === "crew";
  const showSettings = view === "all" || view === "settings";

  const handleReset = () => {
    if (cfg) {
      setDraft(configToDraft(cfg));
      setCustomModelFields({});
      setSaveError(null);
      setSaveSuccess(null);
    }
  };

  const handleSave = async (e: FormEvent) => {
    e.preventDefault();
    if (!draft || !canEdit || saving) {
      return;
    }
    setSaveError(null);
    setSaveSuccess(null);

    const { payload, error: localErr } = draftToPayload(draft);
    if (localErr || !payload) {
      setSaveError(localErr || "Invalid configuration payload");
      return;
    }

    setSaving(true);
    try {
      const res = await updateConfig(payload);
      setData(res);
      if (res.config) {
        setDraft(configToDraft(res.config));
      }
      setSaveSuccess({
        changedSections: res.changed_sections ?? [],
        restartRequired: res.restart_required ?? [],
      });
      onConfigUpdated?.();
    } catch (err: unknown) {
      setSaveError(
        err instanceof Error ? err.message : "Failed to save configuration"
      );
    } finally {
      setSaving(false);
    }
  };

  const updateAgentRole = (
    roleKey: EditableAgentRoleKey,
    updater: (prev: RoleConfig) => RoleConfig
  ) => {
    setDraft((prev) => {
      if (!prev) return prev;
      return {
        ...prev,
        crew: {
          ...prev.crew,
          [roleKey]: updater(prev.crew[roleKey]),
        },
      };
    });
  };

  const updateTier = (
    roleKey: EditableAgentRoleKey,
    tierIdx: number,
    patch: Partial<ModelTier>
  ) => {
    updateAgentRole(roleKey, (role) => {
      const tiers = [...(role.tiers ?? [])];
      tiers[tierIdx] = { ...tiers[tierIdx], ...patch };
      return { ...role, tiers };
    });
  };

  const getHarnessOptionsFor = (currentValue?: string) => {
    if (!capabilities || capabilities.length === 0) {
      return HARNESS_OPTIONS;
    }
    const available = capabilities.filter((h) => h.available);
    if (available.length === 0) {
      return HARNESS_OPTIONS;
    }
    const opts = available.map((h) => ({ value: h.id, label: h.label }));
    if (currentValue && !opts.some((o) => o.value === currentValue)) {
      const fallback = HARNESS_OPTIONS.find((h) => h.value === currentValue);
      opts.push(
        fallback ?? {
          value: currentValue,
          label: `${currentValue} (unconfigured)`,
        }
      );
    }
    return opts;
  };

  const getModelsForHarness = (harness?: string): string[] | undefined => {
    if (!capabilities || !harness) return undefined;
    const found = capabilities.find((h) => h.id === harness);
    return found && found.models.length > 0 ? found.models : undefined;
  };

  const addTier = (roleKey: EditableAgentRoleKey) => {
    updateAgentRole(roleKey, (role) => {
      const models = getModelsForHarness(role.harness);
      return {
        ...role,
        tiers: [
          ...(role.tiers ?? []),
          { model: models?.[0] ?? MODEL_PRESETS[0] },
        ],
      };
    });
  };

  const removeTier = (roleKey: EditableAgentRoleKey, tierIdx: number) => {
    updateAgentRole(roleKey, (prev) => ({
      ...prev,
      tiers: (prev.tiers ?? []).filter((_, idx) => idx !== tierIdx),
    }));
  };

  const handleApplyKnob = async (knob: KnobState) => {
    const val = knobDrafts[knob.key] ?? knob.value;
    setKnobBusy((prev) => ({ ...prev, [knob.key]: true }));
    setKnobError(null);
    setKnobFeedback(null);
    try {
      const updated = await updateKnob(knob.key, val);
      setKnobs((prev) =>
        prev.map((k) => (k.key === updated.key ? updated : k))
      );
      setKnobDrafts((prev) => ({ ...prev, [updated.key]: updated.value }));
      setKnobFeedback(`Updated ${updated.key} to ${updated.value}.`);
      onCapacityChanged?.();
    } catch (err) {
      setKnobError(
        err instanceof APIError ? err.message : "Failed to update knob"
      );
    } finally {
      setKnobBusy((prev) => ({ ...prev, [knob.key]: false }));
    }
  };

  const handleToggleQueue = async () => {
    if (!capacity || queueBusy || !isOperator) return;
    setQueueBusy(true);
    setKnobError(null);
    setKnobFeedback(null);
    try {
      if (capacity.queue_paused) {
        await resumeQueue();
        setKnobFeedback("Queue resumed.");
      } else {
        await pauseQueue();
        setKnobFeedback("Queue paused.");
      }
      await loadRuntimeKnobs();
      onCapacityChanged?.();
    } catch (err) {
      setKnobError(
        err instanceof APIError ? err.message : "Failed to toggle queue"
      );
    } finally {
      setQueueBusy(false);
    }
  };

  const roleDescriptions: Record<EditableAgentRoleKey, string> = {
    planner:
      "Analyzes GitHub issues, asks human clarification questions, and writes implementation specs.",
    coder:
      "Implements planned changes inside the isolated sandbox and resolves verification feedback.",
    reviewer:
      "Audits git diffs against spec criteria before release and flags elevated risk changes.",
  };

  return (
    <div className="space-y-6">
      {/* Live factory.yaml Configuration Banner */}
      <div className="rounded-xl border border-[#26262A] bg-[#131316] px-5 py-3 text-xs text-[#A1A1AA]">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-sm font-semibold text-[#EDEDED]">
            <Sliders className="h-4 w-4 shrink-0 text-[#B4F224]" />
            <span>Live factory.yaml Configuration</span>
          </div>
          <div className="flex items-center gap-2">
            {serverReadOnly && (
              <span className="rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2.5 py-0.5 font-mono text-[11px] text-[#FBBF24]">
                Server running in read-only config mode
              </span>
            )}
            {!serverReadOnly && isViewerOnly && (
              <span className="rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-2.5 py-0.5 font-mono text-[11px] text-[#FBBF24]">
                Operator role required to save changes
              </span>
            )}
            <button
              type="button"
              onClick={() => setShowConfigDetails((v) => !v)}
              className="rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 text-[11px] text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
            >
              {showConfigDetails ? "Hide details" : "Schema & restart details"}
            </button>
          </div>
        </div>
        {showConfigDetails && (
          <p className="mt-2.5 border-t border-[#26262A] pt-2.5 leading-relaxed">
            Edits are validated against the{" "}
            <code className="rounded border border-[#26262A] bg-[#0E0E10] px-1 py-0.5 font-mono text-[11px] text-[#EDEDED]">
              factory.yaml
            </code>{" "}
            schema and persisted atomically.{" "}
            <strong className="font-medium text-[#34D399]">
              Applies to new runs immediately:
            </strong>{" "}
            <code className="font-mono text-[#EDEDED]">crew</code>,{" "}
            <code className="font-mono text-[#EDEDED]">verify</code>,{" "}
            <code className="font-mono text-[#EDEDED]">sandbox</code>,{" "}
            <code className="font-mono text-[#EDEDED]">project</code> labels &amp;
            branch settings,{" "}
            <code className="font-mono text-[#EDEDED]">retro</code> model/caps, and{" "}
            <code className="font-mono text-[#EDEDED]">preemption</code>{" "}
            thresholds.{" "}
            <strong className="font-medium text-[#FBBF24]">
              Requires core restart:
            </strong>{" "}
            <code className="font-mono text-[#EDEDED]">plugins</code>,{" "}
            <code className="font-mono text-[#EDEDED]">project.name</code> /{" "}
            <code className="font-mono text-[#EDEDED]">project.repo</code>,{" "}
            <code className="font-mono text-[#EDEDED]">retro.enabled</code> /{" "}
            <code className="font-mono text-[#EDEDED]">retro.plugin</code> / cron
            schedules, and{" "}
            <code className="font-mono text-[#EDEDED]">preemption.enabled</code>.
          </p>
        )}
      </div>

      {showSettings && ports && (
        <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
            <h3 className="text-sm font-semibold text-[#EDEDED]">
              Factory Host Ports
            </h3>
            <span className="text-xs text-[#71717A]">
              Non-secret host bindings for this factory stack
            </span>
          </div>
          <dl className="mt-4 grid gap-3 text-xs sm:grid-cols-2">
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-3">
              <dt className="text-[#71717A]">Core API</dt>
              <dd className="mt-1 flex items-baseline justify-between gap-2 font-mono tabular-nums">
                <span className="font-semibold text-[#EDEDED]">
                  {ports.bind_addr ||
                    (ports.core_port ? `127.0.0.1:${ports.core_port}` : "—")}
                </span>
                {ports.core_port !== undefined && (
                  <span className="rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 text-[11px] text-[#A1A1AA]">
                    port {ports.core_port}
                  </span>
                )}
              </dd>
            </div>
            <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-3">
              <dt className="text-[#71717A]">Dashboard</dt>
              <dd className="mt-1 flex items-baseline justify-between gap-2 font-mono tabular-nums">
                <span className="font-semibold text-[#34D399]">
                  {ports.dashboard_addr ||
                    (ports.dashboard_port
                      ? `127.0.0.1:${ports.dashboard_port}`
                      : "—")}
                </span>
                {ports.dashboard_port !== undefined && (
                  <span className="rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 text-[11px] text-[#A1A1AA]">
                    port {ports.dashboard_port}
                  </span>
                )}
              </dd>
            </div>
          </dl>
        </section>
      )}

      {cfg && draft ? (
        <form onSubmit={handleSave} className="space-y-6">
          {/* Action Bar */}
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#26262A] bg-[#131316] px-5 py-3.5">
            <div className="text-xs text-[#A1A1AA]">
              All changes are recorded as{" "}
              <code className="font-mono text-[#EDEDED]">config_updated</code>{" "}
              audit events.{" "}
              <code className="font-mono text-[#FBBF24]">risk_policy</code> is
              locked to host edits only.
            </div>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={handleReset}
                disabled={!canEdit || saving}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 text-xs font-medium text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED] disabled:cursor-not-allowed disabled:opacity-40"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                <span>Reset</span>
              </button>
              <button
                type="submit"
                disabled={!canEdit || saving}
                className="inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-4 py-1.5 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-40"
              >
                <Save className="h-3.5 w-3.5" />
                <span>{saving ? "Saving..." : "Save Configuration"}</span>
              </button>
            </div>
          </div>

          {saveError && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 px-4 py-3 text-xs text-[#F87171]"
            >
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <div>
                <div className="font-semibold">
                  Configuration update rejected
                </div>
                <div className="mt-0.5 font-mono">{saveError}</div>
              </div>
            </div>
          )}

          {saveSuccess && (
            <div
              role="status"
              className="space-y-2 rounded-xl border border-[#34D399]/35 bg-[#34D399]/10 px-4 py-3 text-xs text-[#34D399]"
            >
              <div className="flex items-center gap-2 font-semibold">
                <CheckCircle2 className="h-4 w-4 shrink-0" />
                <span>
                  Configuration saved to factory.yaml
                  {saveSuccess.changedSections.length > 0
                    ? ` (${saveSuccess.changedSections.join(", ")})`
                    : " (no changes)"}
                </span>
              </div>
              {saveSuccess.restartRequired.length > 0 && (
                <div className="rounded-lg border border-[#FBBF24]/30 bg-[#FBBF24]/10 px-3 py-2 text-[#FBBF24]">
                  <strong>Core restart required</strong> for:{" "}
                  <code className="font-mono">
                    {saveSuccess.restartRequired.join(", ")}
                  </code>
                </div>
              )}
            </div>
          )}

          {/* CREW VIEW: 5 Role Cards (Planner, Coder, Reviewer, Release, Retro) */}
          {showCrew && (
            <section className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[#26262A] pb-3">
                <div className="flex flex-wrap items-center gap-1.5">
                  {(
                    [
                      { id: "core", label: "Core Crew (Planner · Coder · Reviewer)" },
                      { id: "release_retro", label: "Release, Retro & Chat" },
                      { id: "capacity", label: "Capacity & Knobs" },
                      { id: "all", label: "All" },
                    ] as const
                  ).map((tab) => {
                    const active = crewTab === tab.id;
                    return (
                      <button
                        key={tab.id}
                        type="button"
                        onClick={() => setCrewTab(tab.id)}
                        className={`rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                          active
                            ? "bg-[#B4F224] text-[#09090B]"
                            : "border border-[#26262A] bg-[#0E0E10] text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED]"
                        }`}
                      >
                        {tab.label}
                      </button>
                    );
                  })}
                </div>
                <div className="flex items-center gap-3">
                  <div className="flex items-center gap-2">
                    <label
                      htmlFor="cfg-crew-max-rounds"
                      className="text-xs text-[#A1A1AA]"
                    >
                      Max Rounds / Tier
                    </label>
                    <input
                      id="cfg-crew-max-rounds"
                      type="number"
                      min={1}
                      disabled={!canEdit}
                      value={draft.crew.max_rounds_per_tier}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          crew: {
                            ...draft.crew,
                            max_rounds_per_tier: Number(e.target.value),
                          },
                        })
                      }
                      className="w-16 rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1 font-mono text-xs tabular-nums text-[#EDEDED] focus:border-[#B4F224] focus:outline-none disabled:opacity-50"
                    />
                  </div>
                  <ApplyBadge kind="immediate" />
                </div>
              </div>

              <div
                className={
                  crewTab === "core" || crewTab === "all"
                    ? "grid gap-4 md:grid-cols-2 xl:grid-cols-3"
                    : "hidden"
                }
              >
                {(["planner", "coder", "reviewer"] as const).map((roleKey) => {
                  const role = draft.crew[roleKey];
                  const tiers = role.tiers ?? [];
                  return (
                    <div
                      key={roleKey}
                      data-testid={`crew-role-card-${roleKey}`}
                      className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#131316] p-5"
                    >
                      <div>
                        <div className="flex items-start justify-between gap-3 border-b border-[#26262A] pb-3">
                          <div>
                            <div className="flex items-center gap-2">
                              <h4 className="font-mono text-sm font-semibold capitalize text-[#EDEDED]">
                                {roleKey}
                              </h4>
                              <span className="rounded-full border border-[#34D399]/30 bg-[#34D399]/10 px-2 py-0.5 font-mono text-[10px] font-medium text-[#34D399]">
                                Enabled
                              </span>
                            </div>
                            <p className="mt-1 text-xs text-[#71717A]">
                              {roleDescriptions[roleKey]}
                            </p>
                          </div>
                        </div>

                        <div className="mt-4 grid gap-3 sm:grid-cols-2">
                          <div>
                            <label
                              htmlFor={`cfg-crew-${roleKey}-harness`}
                              className={labelClasses}
                            >
                              Default Harness
                            </label>
                            <select
                              id={`cfg-crew-${roleKey}-harness`}
                              disabled={!canEdit}
                              value={role.harness ?? "claude-code"}
                              onChange={(e) => {
                                const nextHarness = e.target.value;
                                updateAgentRole(roleKey, (prev) => ({
                                  ...prev,
                                  harness: nextHarness,
                                  tiers: (prev.tiers ?? []).map((t) => {
                                    const eff = t.harness || nextHarness;
                                    return supportsReasoningEffort(eff)
                                      ? t
                                      : { ...t, reasoning_effort: undefined };
                                  }),
                                }));
                              }}
                              className={inputClasses}
                            >
                              {getHarnessOptionsFor(role.harness).map((h) => (
                                <option key={h.value} value={h.value}>
                                  {h.label}
                                </option>
                              ))}
                            </select>
                          </div>

                          <div>
                            <label
                              htmlFor={`cfg-crew-${roleKey}-plugin`}
                              className={labelClasses}
                            >
                              Plugin
                            </label>
                            <input
                              id={`cfg-crew-${roleKey}-plugin`}
                              type="text"
                              disabled={!canEdit}
                              value={role.plugin}
                              onChange={(e) =>
                                updateAgentRole(roleKey, (prev) => ({
                                  ...prev,
                                  plugin: e.target.value,
                                }))
                              }
                              className={inputClasses}
                            />
                          </div>
                        </div>

                        <div className="mt-4 space-y-2.5">
                          <div className="flex items-center justify-between">
                            <span className="font-mono text-[11px] font-medium uppercase tracking-wider text-[#71717A]">
                              Escalation Tiers ({tiers.length})
                            </span>
                            <button
                              type="button"
                              disabled={!canEdit}
                              onClick={() => addTier(roleKey)}
                              className="inline-flex items-center gap-1 rounded-md border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED] transition-colors hover:border-[#3F3F46] disabled:opacity-40"
                            >
                              <Plus className="h-3 w-3" />
                              <span>Add Tier</span>
                            </button>
                          </div>

                          {tiers.map((tier, idx) => {
                            const fieldKey = `${roleKey}-${idx}`;
                            const effectiveHarness =
                              tier.harness || role.harness || "claude-code";
                            const canSetReasoning =
                              supportsReasoningEffort(effectiveHarness);
                            return (
                              <div
                                key={idx}
                                className="grid grid-cols-1 items-start gap-2 rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5 sm:grid-cols-[1fr_130px_110px_auto]"
                              >
                                <ModelSelectField
                                  id={`cfg-crew-${roleKey}-tier-${idx}-model`}
                                  label={`T${idx} Model`}
                                  value={tier.model}
                                  models={getModelsForHarness(effectiveHarness)}
                                  disabled={!canEdit}
                                  customMode={Boolean(
                                    customModelFields[fieldKey]
                                  )}
                                  onToggleCustom={(enabled) =>
                                    setCustomModelFields((prev) => ({
                                      ...prev,
                                      [fieldKey]: enabled,
                                    }))
                                  }
                                  onChange={(nextModel) =>
                                    updateTier(roleKey, idx, {
                                      model: nextModel,
                                    })
                                  }
                                />
                                <div>
                                  <label
                                    htmlFor={`cfg-crew-${roleKey}-tier-${idx}-harness`}
                                    className="block text-[11px] text-[#A1A1AA]"
                                  >
                                    Harness Override
                                  </label>
                                  <select
                                    id={`cfg-crew-${roleKey}-tier-${idx}-harness`}
                                    disabled={!canEdit}
                                    value={tier.harness ?? ""}
                                    onChange={(e) => {
                                      const nextHarness = e.target.value || undefined;
                                      const nextEff = nextHarness || role.harness;
                                      updateTier(roleKey, idx, {
                                        harness: nextHarness,
                                        ...(supportsReasoningEffort(nextEff)
                                          ? {}
                                          : { reasoning_effort: undefined }),
                                      });
                                    }}
                                    className={inputClasses}
                                  >
                                    <option value="">(role default)</option>
                                    {getHarnessOptionsFor(tier.harness).map((h) => (
                                      <option key={h.value} value={h.value}>
                                        {h.value}
                                      </option>
                                    ))}
                                  </select>
                                </div>
                                <div>
                                  <label
                                    htmlFor={`cfg-crew-${roleKey}-tier-${idx}-reasoning`}
                                    className="block text-[11px] text-[#A1A1AA]"
                                  >
                                    Reasoning
                                  </label>
                                  <select
                                    id={`cfg-crew-${roleKey}-tier-${idx}-reasoning`}
                                    disabled={!canEdit || !canSetReasoning}
                                    value={
                                      canSetReasoning
                                        ? tier.reasoning_effort ?? ""
                                        : ""
                                    }
                                    onChange={(e) =>
                                      updateTier(roleKey, idx, {
                                        reasoning_effort:
                                          e.target.value || undefined,
                                      })
                                    }
                                    title={
                                      canSetReasoning
                                        ? "Reasoning effort (low, medium, high)"
                                        : `Reasoning effort not supported by ${effectiveHarness}`
                                    }
                                    className={inputClasses}
                                  >
                                    {REASONING_EFFORT_OPTIONS.map((opt) => (
                                      <option key={opt.value} value={opt.value}>
                                        {opt.label}
                                      </option>
                                    ))}
                                  </select>
                                </div>
                                <button
                                  type="button"
                                  disabled={!canEdit || tiers.length <= 1}
                                  aria-label={`Remove ${roleKey} tier ${idx}`}
                                  onClick={() => removeTier(roleKey, idx)}
                                  className="mt-5 rounded border border-[#26262A] bg-[#131316] p-1.5 text-[#71717A] transition-colors hover:border-[#F87171]/40 hover:text-[#F87171] disabled:opacity-40"
                                >
                                  <Trash2 className="h-3.5 w-3.5" />
                                </button>
                              </div>
                            );
                          })}
                        </div>
                      </div>

                      <p className="mt-3 border-t border-[#26262A] pt-2.5 font-mono text-[11px] text-[#71717A]">
                        Escalates sequentially T0 → T
                        {Math.max(0, tiers.length - 1)} after{" "}
                        {draft.crew.max_rounds_per_tier} failed rounds per tier.
                      </p>
                    </div>
                  );
                })}
              </div>

              <div
                className={
                  crewTab === "release_retro" || crewTab === "all"
                    ? "grid gap-4 md:grid-cols-2"
                    : "hidden"
                }
              >
                {/* Release Role Card */}
                <div
                  data-testid="crew-role-card-release"
                  className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#131316] p-5"
                >
                  <div>
                    <div className="flex items-start justify-between gap-3 border-b border-[#26262A] pb-3">
                      <div>
                        <div className="flex items-center gap-2">
                          <h4 className="font-mono text-sm font-semibold capitalize text-[#EDEDED]">
                            release
                          </h4>
                          <span
                            className={`rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium ${
                              draft.crew.release.auto_merge
                                ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                                : "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]"
                            }`}
                          >
                            {draft.crew.release.auto_merge
                              ? "Auto-merge On"
                              : "Manual Merge"}
                          </span>
                        </div>
                        <p className="mt-1 text-xs text-[#71717A]">
                          Creates and merges pull requests for verified low-risk
                          runs.
                        </p>
                      </div>
                    </div>

                    <div className="mt-4 space-y-3">
                      <div className="grid gap-3 sm:grid-cols-2">
                        <div>
                          <label
                            htmlFor="cfg-crew-release-plugin"
                            className={labelClasses}
                          >
                            Plugin
                          </label>
                          <input
                            id="cfg-crew-release-plugin"
                            type="text"
                            disabled={!canEdit}
                            value={draft.crew.release.plugin}
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                crew: {
                                  ...draft.crew,
                                  release: {
                                    ...draft.crew.release,
                                    plugin: e.target.value,
                                  },
                                },
                              })
                            }
                            className={inputClasses}
                          />
                        </div>
                        <div>
                          <label
                            htmlFor="cfg-crew-release-merge-method"
                            className={labelClasses}
                          >
                            Merge Method
                          </label>
                          <select
                            id="cfg-crew-release-merge-method"
                            disabled={!canEdit}
                            value={draft.crew.release.merge_method || "squash"}
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                crew: {
                                  ...draft.crew,
                                  release: {
                                    ...draft.crew.release,
                                    merge_method: e.target.value,
                                  },
                                },
                              })
                            }
                            className={inputClasses}
                          >
                            {MERGE_METHOD_OPTIONS.map((m) => (
                              <option key={m} value={m}>
                                {m}
                              </option>
                            ))}
                          </select>
                        </div>
                      </div>

                      <label className="flex cursor-pointer items-center justify-between rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2.5 text-xs text-[#EDEDED]">
                        <span>Auto-merge low-risk verified PRs</span>
                        <input
                          id="cfg-crew-release-auto-merge"
                          type="checkbox"
                          disabled={!canEdit}
                          checked={Boolean(draft.crew.release.auto_merge)}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              crew: {
                                ...draft.crew,
                                release: {
                                  ...draft.crew.release,
                                  auto_merge: e.target.checked,
                                },
                              },
                            })
                          }
                          className="h-4 w-4 accent-[#B4F224]"
                        />
                      </label>
                    </div>
                  </div>

                  <p className="mt-3 border-t border-[#26262A] pt-2.5 font-mono text-[11px] text-[#71717A]">
                    High-risk PRs always hold for human approval regardless of
                    auto-merge setting.
                  </p>
                </div>

                {/* Retro Role Card (5th role card) */}
                <div
                  data-testid="crew-role-card-retro"
                  className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#131316] p-5 md:col-span-2"
                >
                  <div>
                    <div className="flex flex-wrap items-start justify-between gap-3 border-b border-[#26262A] pb-3">
                      <div>
                        <div className="flex items-center gap-2">
                          <History className="h-4 w-4 text-[#A1A1AA]" />
                          <h4 className="font-mono text-sm font-semibold capitalize text-[#EDEDED]">
                            retro
                          </h4>
                          <span
                            className={`rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium ${
                              draft.retro.enabled
                                ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                                : "border-[#26262A] bg-[#0E0E10] text-[#71717A]"
                            }`}
                          >
                            {draft.retro.enabled ? "Enabled" : "Disabled"}
                          </span>
                          <ApplyBadge kind="mixed" />
                        </div>
                        <p className="mt-1 text-xs text-[#71717A]">
                          Clusters repeated failure patterns and proposes fixes
                          within the weekly PR cap.
                        </p>
                      </div>

                      <label className="flex cursor-pointer items-center gap-2 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 text-xs text-[#EDEDED]">
                        <input
                          id="cfg-retro-enabled"
                          type="checkbox"
                          disabled={!canEdit}
                          checked={draft.retro.enabled}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                enabled: e.target.checked,
                              },
                            })
                          }
                          className="h-4 w-4 accent-[#B4F224]"
                        />
                        <span>
                          Enable Retro{" "}
                          <span className="text-[#FBBF24]">(restart)</span>
                        </span>
                      </label>
                    </div>

                    <div className="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                      <div>
                        <label
                          htmlFor="cfg-retro-harness"
                          className={labelClasses}
                        >
                          Harness
                        </label>
                        <select
                          id="cfg-retro-harness"
                          disabled={!canEdit}
                          value={draft.retro.harness}
                          onChange={(e) => {
                            const nextHarness = e.target.value;
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                harness: nextHarness,
                                ...(supportsReasoningEffort(nextHarness)
                                  ? {}
                                  : { reasoning_effort: undefined }),
                              },
                            });
                          }}
                          className={inputClasses}
                        >
                          {getHarnessOptionsFor(draft.retro.harness).map((h) => (
                            <option key={h.value} value={h.value}>
                              {h.label}
                            </option>
                          ))}
                        </select>
                      </div>

                      <ModelSelectField
                        id="cfg-retro-model"
                        label="Model"
                        value={draft.retro.model}
                        models={getModelsForHarness(draft.retro.harness)}
                        disabled={!canEdit}
                        customMode={Boolean(customModelFields["retro"])}
                        onToggleCustom={(enabled) =>
                          setCustomModelFields((prev) => ({
                            ...prev,
                            retro: enabled,
                          }))
                        }
                        onChange={(nextModel) =>
                          setDraft({
                            ...draft,
                            retro: { ...draft.retro, model: nextModel },
                          })
                        }
                      />

                      <div>
                        <label
                          htmlFor="cfg-retro-reasoning"
                          className={labelClasses}
                        >
                          Reasoning Effort
                        </label>
                        <select
                          id="cfg-retro-reasoning"
                          disabled={
                            !canEdit ||
                            !supportsReasoningEffort(draft.retro.harness)
                          }
                          value={
                            supportsReasoningEffort(draft.retro.harness)
                              ? draft.retro.reasoning_effort ?? ""
                              : ""
                          }
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                reasoning_effort: e.target.value || undefined,
                              },
                            })
                          }
                          className={inputClasses}
                        >
                          {REASONING_EFFORT_OPTIONS.map((opt) => (
                            <option key={opt.value} value={opt.value}>
                              {opt.label}
                            </option>
                          ))}
                        </select>
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-plugin"
                          className={labelClasses}
                        >
                          Plugin{" "}
                          <span className="text-[#FBBF24]">(restart)</span>
                        </label>
                        <input
                          id="cfg-retro-plugin"
                          type="text"
                          disabled={!canEdit}
                          value={draft.retro.plugin}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                plugin: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-core-repo"
                          className={labelClasses}
                        >
                          Core Repo
                        </label>
                        <input
                          id="cfg-retro-core-repo"
                          type="text"
                          disabled={!canEdit}
                          value={draft.retro.core_repo}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                core_repo: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-scan-cron"
                          className={labelClasses}
                        >
                          Scan Cron{" "}
                          <span className="text-[#FBBF24]">(restart)</span>
                        </label>
                        <input
                          id="cfg-retro-scan-cron"
                          type="text"
                          disabled={!canEdit}
                          value={draft.retro.scan_cron}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                scan_cron: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-pr-cron"
                          className={labelClasses}
                        >
                          PR Cron{" "}
                          <span className="text-[#FBBF24]">(restart)</span>
                        </label>
                        <input
                          id="cfg-retro-pr-cron"
                          type="text"
                          disabled={!canEdit}
                          value={draft.retro.pr_cron}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                pr_cron: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-max-prs"
                          className={labelClasses}
                        >
                          Max PRs / Week
                        </label>
                        <input
                          id="cfg-retro-max-prs"
                          type="number"
                          min={0}
                          disabled={!canEdit}
                          value={draft.retro.max_prs_per_week}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                max_prs_per_week: Number(e.target.value),
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-retro-min-occ"
                          className={labelClasses}
                        >
                          Min Occurrences
                        </label>
                        <input
                          id="cfg-retro-min-occ"
                          type="number"
                          min={1}
                          disabled={!canEdit}
                          value={draft.retro.min_occurrences}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              retro: {
                                ...draft.retro,
                                min_occurrences: Number(e.target.value),
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>
                    </div>
                  </div>

                  <p className="mt-3 border-t border-[#26262A] pt-2.5 font-mono text-[11px] text-[#71717A]">
                    Proposals beyond max_prs_per_week downgrade automatically to
                    GitHub issues.
                  </p>
                </div>

                {/* Factory AI Assistant (Ask AI) Card */}
                <div
                  data-testid="crew-role-card-chat"
                  className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#131316] p-5 md:col-span-2"
                >
                  <div>
                    <div className="flex flex-wrap items-start justify-between gap-3 border-b border-[#26262A] pb-3">
                      <div>
                        <div className="flex items-center gap-2">
                          <Bot className="h-4 w-4 text-[#B4F224]" />
                          <h4 className="font-mono text-sm font-semibold text-[#EDEDED]">
                            AI Assistant (Ask AI)
                          </h4>
                          <ApplyBadge kind="immediate" />
                        </div>
                        <p className="mt-0.5 text-xs text-[#A1A1AA]">
                          Read-only operator assistant. Leave harness/model blank to
                          inherit the cheapest configured crew tier.
                        </p>
                      </div>

                      <label className="flex cursor-pointer items-center gap-2 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 text-xs text-[#EDEDED]">
                        <input
                          id="cfg-chat-enabled"
                          type="checkbox"
                          disabled={!canEdit}
                          checked={draft.chat.enabled ?? true}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              chat: {
                                ...draft.chat,
                                enabled: e.target.checked,
                              },
                            })
                          }
                          className="h-4 w-4 accent-[#B4F224]"
                        />
                        <span>Enable AI Assistant</span>
                      </label>
                    </div>

                    <div className="mt-4 grid grid-cols-1 gap-3 sm:grid-cols-3">
                      <div>
                        <label
                          htmlFor="cfg-chat-harness"
                          className="block font-mono text-[11px] uppercase tracking-wider text-[#A1A1AA]"
                        >
                          Harness
                        </label>
                        <select
                          id="cfg-chat-harness"
                          disabled={!canEdit}
                          value={draft.chat.harness ?? ""}
                          onChange={(e) => {
                            const nextHarness = e.target.value;
                            setDraft({
                              ...draft,
                              chat: {
                                ...draft.chat,
                                harness: nextHarness,
                                ...(supportsReasoningEffort(nextHarness)
                                  ? {}
                                  : { reasoning_effort: "" }),
                              },
                            });
                          }}
                          className={inputClasses}
                        >
                          <option value="">(Inherit from crew)</option>
                          {HARNESS_OPTIONS.map((h) => (
                            <option key={h.value} value={h.value}>
                              {h.label}
                            </option>
                          ))}
                        </select>
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-chat-model"
                          className="block font-mono text-[11px] uppercase tracking-wider text-[#A1A1AA]"
                        >
                          Model
                        </label>
                        <input
                          id="cfg-chat-model"
                          type="text"
                          disabled={!canEdit}
                          placeholder="(Inherit from crew)"
                          value={draft.chat.model ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              chat: { ...draft.chat, model: e.target.value },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>

                      <div>
                        <label
                          htmlFor="cfg-chat-reasoning"
                          className="block font-mono text-[11px] uppercase tracking-wider text-[#A1A1AA]"
                        >
                          Reasoning Effort
                        </label>
                        <select
                          id="cfg-chat-reasoning"
                          disabled={
                            !canEdit ||
                            !supportsReasoningEffort(draft.chat.harness)
                          }
                          value={draft.chat.reasoning_effort ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              chat: {
                                ...draft.chat,
                                reasoning_effort: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        >
                          <option value="">(Default)</option>
                          <option value="low">low</option>
                          <option value="medium">medium</option>
                          <option value="high">high</option>
                        </select>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </section>
          )}

          {/* SETTINGS VIEW: Project, Verify, Sandbox, Preemption, Plugins */}
          {showSettings && (
            <>
              {/* 1. Project Section */}
              <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
                  <h3 className="text-sm font-semibold text-[#EDEDED]">
                    Project Configuration
                  </h3>
                  <ApplyBadge kind="mixed" />
                </div>
                <div className="mt-4 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                  <div>
                    <label htmlFor="cfg-project-name" className={labelClasses}>
                      Project Name{" "}
                      <span className="text-[#FBBF24]">(restart required)</span>
                    </label>
                    <input
                      id="cfg-project-name"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.name}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: { ...draft.project, name: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-project-repo" className={labelClasses}>
                      Repository{" "}
                      <span className="text-[#FBBF24]">(restart required)</span>
                    </label>
                    <input
                      id="cfg-project-repo"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.repo}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: { ...draft.project, repo: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor="cfg-project-default-branch"
                      className={labelClasses}
                    >
                      Default Branch
                    </label>
                    <input
                      id="cfg-project-default-branch"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.default_branch}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: {
                            ...draft.project,
                            default_branch: e.target.value,
                          },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor="cfg-project-branch-prefix"
                      className={labelClasses}
                    >
                      Branch Prefix
                    </label>
                    <input
                      id="cfg-project-branch-prefix"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.branch_prefix}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: {
                            ...draft.project,
                            branch_prefix: e.target.value,
                          },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor="cfg-project-trigger-label"
                      className={labelClasses}
                    >
                      Trigger Label
                    </label>
                    <input
                      id="cfg-project-trigger-label"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.trigger_label}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: {
                            ...draft.project,
                            trigger_label: e.target.value,
                          },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor="cfg-project-waiting-label"
                      className={labelClasses}
                    >
                      Waiting Label
                    </label>
                    <input
                      id="cfg-project-waiting-label"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.waiting_label}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: {
                            ...draft.project,
                            waiting_label: e.target.value,
                          },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor="cfg-project-risky-label"
                      className={labelClasses}
                    >
                      Risky Label
                    </label>
                    <input
                      id="cfg-project-risky-label"
                      type="text"
                      disabled={!canEdit}
                      value={draft.project.risky_label}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          project: {
                            ...draft.project,
                            risky_label: e.target.value,
                          },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                </div>
                <dl className="mt-4 text-xs">
                  <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-3">
                    <dt className="flex items-center gap-1.5 text-[#A1A1AA]">
                      <KeyRound className="h-3.5 w-3.5 text-[#38BDF8]" />
                      Git Commit Signing
                    </dt>
                    <dd className="mt-1.5 flex flex-wrap items-center gap-2 font-mono text-xs">
                      {gitSigning?.enabled ? (
                        <>
                          <span className="rounded border border-[#34D399]/35 bg-[#34D399]/10 px-2 py-0.5 text-[#34D399]">
                            enabled
                          </span>
                          {gitSigning.method && (
                            <span className="rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 text-[#EDEDED]">
                              method: {gitSigning.method}
                            </span>
                          )}
                          <span className="rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 text-[#EDEDED]">
                            sign_tags: {gitSigning.sign_tags ? "true" : "false"}
                          </span>
                          <span
                            className={
                              gitSigning.key_configured
                                ? "rounded border border-[#34D399]/30 bg-[#34D399]/10 px-2 py-0.5 text-[#34D399]"
                                : "rounded border border-[#F87171]/35 bg-[#F87171]/10 px-2 py-0.5 text-[#F87171]"
                            }
                          >
                            {gitSigning.key_configured
                              ? "key configured"
                              : "key missing"}
                          </span>
                        </>
                      ) : (
                        <span className="rounded border border-[#26262A] bg-[#131316] px-2 py-0.5 text-[#71717A]">
                          disabled
                        </span>
                      )}
                    </dd>
                  </div>
                </dl>
              </section>

              {/* Verify Commands & Sandbox Limits */}
              <div className="grid gap-6 lg:grid-cols-2">
                <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
                    <div className="flex items-center gap-2">
                      <Terminal className="h-4 w-4 text-[#34D399]" />
                      <h3 className="text-sm font-semibold text-[#EDEDED]">
                        Verify Commands
                      </h3>
                    </div>
                    <ApplyBadge kind="immediate" />
                  </div>
                  <div className="mt-4 space-y-3">
                    <div>
                      <label
                        htmlFor="cfg-verify-build"
                        className={labelClasses}
                      >
                        Build Command (optional)
                      </label>
                      <input
                        id="cfg-verify-build"
                        type="text"
                        disabled={!canEdit}
                        value={draft.verify.build}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            verify: { ...draft.verify, build: e.target.value },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label htmlFor="cfg-verify-test" className={labelClasses}>
                        Test Command
                      </label>
                      <input
                        id="cfg-verify-test"
                        type="text"
                        disabled={!canEdit}
                        value={draft.verify.test}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            verify: { ...draft.verify, test: e.target.value },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label htmlFor="cfg-verify-lint" className={labelClasses}>
                        Lint Command
                      </label>
                      <input
                        id="cfg-verify-lint"
                        type="text"
                        disabled={!canEdit}
                        value={draft.verify.lint}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            verify: { ...draft.verify, lint: e.target.value },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div className="pt-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-medium text-[#71717A]">
                          Custom Checks
                        </span>
                        <button
                          type="button"
                          disabled={!canEdit}
                          onClick={() =>
                            setDraft({
                              ...draft,
                              verify: {
                                ...draft.verify,
                                custom: [
                                  ...draft.verify.custom,
                                  { name: "", command: "" },
                                ],
                              },
                            })
                          }
                          className="inline-flex items-center gap-1 rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 text-[11px] text-[#EDEDED] hover:border-[#3F3F46] disabled:opacity-40"
                        >
                          <Plus className="h-3 w-3" />
                          Add Check
                        </button>
                      </div>
                      <div className="mt-2 space-y-2">
                        {draft.verify.custom.map((chk, idx) => (
                          <div
                            key={idx}
                            className="grid grid-cols-[1fr_2fr_auto] items-end gap-2"
                          >
                            <input
                              aria-label={`Custom check ${idx} name`}
                              placeholder="name"
                              type="text"
                              disabled={!canEdit}
                              value={chk.name}
                              onChange={(e) => {
                                const next = [...draft.verify.custom];
                                next[idx] = {
                                  ...next[idx],
                                  name: e.target.value,
                                };
                                setDraft({
                                  ...draft,
                                  verify: { ...draft.verify, custom: next },
                                });
                              }}
                              className={inputClasses}
                            />
                            <input
                              aria-label={`Custom check ${idx} command`}
                              placeholder="command"
                              type="text"
                              disabled={!canEdit}
                              value={chk.command}
                              onChange={(e) => {
                                const next = [...draft.verify.custom];
                                next[idx] = {
                                  ...next[idx],
                                  command: e.target.value,
                                };
                                setDraft({
                                  ...draft,
                                  verify: { ...draft.verify, custom: next },
                                });
                              }}
                              className={inputClasses}
                            />
                            <button
                              type="button"
                              disabled={!canEdit}
                              aria-label={`Remove custom check ${idx}`}
                              onClick={() =>
                                setDraft({
                                  ...draft,
                                  verify: {
                                    ...draft.verify,
                                    custom: draft.verify.custom.filter(
                                      (_, i) => i !== idx
                                    ),
                                  },
                                })
                              }
                              className="mb-0.5 rounded border border-[#26262A] bg-[#0E0E10] p-1.5 text-[#71717A] hover:text-[#F87171] disabled:opacity-40"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          </div>
                        ))}
                      </div>
                    </div>
                  </div>
                </section>

                {/* Sandbox Section */}
                <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
                    <div className="flex items-center gap-2">
                      <Cpu className="h-4 w-4 text-[#A1A1AA]" />
                      <h3 className="text-sm font-semibold text-[#EDEDED]">
                        Sandbox Limits &amp; Timeouts
                      </h3>
                    </div>
                    <ApplyBadge kind="immediate" />
                  </div>
                  <div className="mt-4 grid gap-3 sm:grid-cols-2">
                    <div className="sm:col-span-2">
                      <label htmlFor="cfg-sandbox-backend" className={labelClasses}>
                        Sandbox Mode
                      </label>
                      <select
                        id="cfg-sandbox-backend"
                        disabled={!canEdit}
                        value={
                          draft.sandbox.mode ||
                          (draft.sandbox.backend === "host" ? "host" : "container")
                        }
                        onChange={(e) => {
                          const mode = e.target.value;
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              mode,
                              backend: mode === "host" ? "host" : "docker",
                            },
                          });
                        }}
                        className={inputClasses}
                      >
                        <option value="container">
                          container — isolated container per step
                        </option>
                        <option value="host">
                          host — sandbox off (run directly on host worktree)
                        </option>
                      </select>
                    </div>
                    <div className={draft.sandbox.backend === "host" ? "hidden" : ""}>
                      <label htmlFor="cfg-sandbox-cpu" className={labelClasses}>
                        CPU Limit
                      </label>
                      <input
                        id="cfg-sandbox-cpu"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.cpu_limit}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              cpu_limit: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div className={draft.sandbox.backend === "host" ? "hidden" : ""}>
                      <label
                        htmlFor="cfg-sandbox-memory"
                        className={labelClasses}
                      >
                        Memory Limit
                      </label>
                      <input
                        id="cfg-sandbox-memory"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.memory_limit}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              memory_limit: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div className={draft.sandbox.backend === "host" ? "hidden" : ""}>
                      <label
                        htmlFor="cfg-sandbox-io-weight"
                        className={labelClasses}
                      >
                        IO Weight (10–1000)
                      </label>
                      <input
                        id="cfg-sandbox-io-weight"
                        type="number"
                        min={10}
                        max={1000}
                        disabled={!canEdit}
                        value={draft.sandbox.io_weight}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              io_weight: Number(e.target.value),
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-sandbox-timeout"
                        className={labelClasses}
                      >
                        Step Timeout (e.g. 30m)
                      </label>
                      <input
                        id="cfg-sandbox-timeout"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.step_timeout}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              step_timeout: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-sandbox-devcontainer"
                        className={labelClasses}
                      >
                        Devcontainer Dir
                      </label>
                      <input
                        id="cfg-sandbox-devcontainer"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.devcontainer_dir}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              devcontainer_dir: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-sandbox-workdir"
                        className={labelClasses}
                      >
                        Work Dir
                      </label>
                      <input
                        id="cfg-sandbox-workdir"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.work_dir}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              work_dir: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-sandbox-image"
                        className={labelClasses}
                      >
                        Image Override (optional)
                      </label>
                      <input
                        id="cfg-sandbox-image"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.image ?? ""}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              image: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-sandbox-oauth"
                        className={labelClasses}
                      >
                        OAuth Mount Path (optional)
                      </label>
                      <input
                        id="cfg-sandbox-oauth"
                        type="text"
                        disabled={!canEdit}
                        value={draft.sandbox.oauth_mount_path ?? ""}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sandbox: {
                              ...draft.sandbox,
                              oauth_mount_path: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                  </div>
                </section>
              </div>

              {/* Preemption & Plugins */}
              <div className="grid gap-6 lg:grid-cols-2">
                <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
                    <h3 className="text-sm font-semibold text-[#EDEDED]">
                      Preemption Thresholds
                    </h3>
                    <ApplyBadge kind="mixed" />
                  </div>
                  <div className="mt-4 space-y-3">
                    <label className="flex items-center gap-2 text-xs text-[#EDEDED]">
                      <input
                        id="cfg-preemption-enabled"
                        type="checkbox"
                        disabled={!canEdit}
                        checked={draft.preemption.enabled}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            preemption: {
                              ...draft.preemption,
                              enabled: e.target.checked,
                            },
                          })
                        }
                        className="h-4 w-4 accent-[#B4F224]"
                      />
                      Enable Host Preemption{" "}
                      <span className="text-[#FBBF24]">(restart)</span>
                    </label>
                    <div className="grid gap-3 sm:grid-cols-3">
                      <div>
                        <label
                          htmlFor="cfg-preemption-poll-interval"
                          className={labelClasses}
                        >
                          Poll Interval{" "}
                          <span className="text-[#FBBF24]">(restart)</span>
                        </label>
                        <input
                          id="cfg-preemption-poll-interval"
                          type="text"
                          disabled={!canEdit}
                          value={draft.preemption.poll_interval}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              preemption: {
                                ...draft.preemption,
                                poll_interval: e.target.value,
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>
                      <div>
                        <label
                          htmlFor="cfg-preemption-load"
                          className={labelClasses}
                        >
                          Max Load Avg Ratio
                        </label>
                        <input
                          id="cfg-preemption-load"
                          type="number"
                          step="0.05"
                          min={0.05}
                          disabled={!canEdit}
                          value={draft.preemption.max_load_avg_ratio}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              preemption: {
                                ...draft.preemption,
                                max_load_avg_ratio: Number(e.target.value),
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>
                      <div>
                        <label
                          htmlFor="cfg-preemption-mem"
                          className={labelClasses}
                        >
                          Min Free Mem (MB)
                        </label>
                        <input
                          id="cfg-preemption-mem"
                          type="number"
                          min={0}
                          disabled={!canEdit}
                          value={draft.preemption.min_free_mem_mb}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              preemption: {
                                ...draft.preemption,
                                min_free_mem_mb: Number(e.target.value),
                              },
                            })
                          }
                          className={inputClasses}
                        />
                      </div>
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-preemption-ci-procs"
                        className={labelClasses}
                      >
                        CI Process Patterns (one per line)
                      </label>
                      <textarea
                        id="cfg-preemption-ci-procs"
                        rows={2}
                        disabled={!canEdit}
                        value={draft.preemption.ci_process_patterns_text}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            preemption: {
                              ...draft.preemption,
                              ci_process_patterns_text: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                    <div>
                      <label
                        htmlFor="cfg-preemption-ci-locks"
                        className={labelClasses}
                      >
                        CI Lock Files (one per line)
                      </label>
                      <textarea
                        id="cfg-preemption-ci-locks"
                        rows={2}
                        disabled={!canEdit}
                        value={draft.preemption.ci_lock_files_text}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            preemption: {
                              ...draft.preemption,
                              ci_lock_files_text: e.target.value,
                            },
                          })
                        }
                        className={inputClasses}
                      />
                    </div>
                  </div>
                </section>

                {/* Plugins Settings */}
                <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
                    <div className="flex items-center gap-2">
                      <Plug className="h-4 w-4 text-[#FBBF24]" />
                      <h3 className="text-sm font-semibold text-[#EDEDED]">
                        Plugins Settings
                      </h3>
                    </div>
                    <div className="flex items-center gap-2">
                      <ApplyBadge kind="restart" />
                      <button
                        type="button"
                        disabled={!canEdit}
                        onClick={() =>
                          setDraft({
                            ...draft,
                            plugins: [
                              ...draft.plugins,
                              { name: "", source: "", configText: "" },
                            ],
                          })
                        }
                        className="inline-flex items-center gap-1 rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 text-[11px] text-[#EDEDED] hover:border-[#3F3F46] disabled:opacity-40"
                      >
                        <Plus className="h-3 w-3" />
                        Add Plugin
                      </button>
                    </div>
                  </div>
                  <div className="mt-4 space-y-3">
                    {draft.plugins.length === 0 ? (
                      <div className="text-xs text-[#71717A]">
                        No plugins declared in factory.yaml.
                      </div>
                    ) : (
                      draft.plugins.map((pl, idx) => (
                        <div
                          key={idx}
                          className="space-y-2.5 rounded-lg border border-[#26262A] bg-[#0E0E10] p-3"
                        >
                          <div className="grid items-end gap-3 sm:grid-cols-[1fr_2fr_auto]">
                            <div>
                              <label
                                htmlFor={`cfg-plugin-${idx}-name`}
                                className={labelClasses}
                              >
                                Name
                              </label>
                              <input
                                id={`cfg-plugin-${idx}-name`}
                                type="text"
                                disabled={!canEdit}
                                value={pl.name}
                                onChange={(e) => {
                                  const next = [...draft.plugins];
                                  next[idx] = {
                                    ...next[idx],
                                    name: e.target.value,
                                  };
                                  setDraft({ ...draft, plugins: next });
                                }}
                                className={inputClasses}
                              />
                            </div>
                            <div>
                              <label
                                htmlFor={`cfg-plugin-${idx}-source`}
                                className={labelClasses}
                              >
                                Source
                              </label>
                              <input
                                id={`cfg-plugin-${idx}-source`}
                                type="text"
                                disabled={!canEdit}
                                value={pl.source}
                                onChange={(e) => {
                                  const next = [...draft.plugins];
                                  next[idx] = {
                                    ...next[idx],
                                    source: e.target.value,
                                  };
                                  setDraft({ ...draft, plugins: next });
                                }}
                                className={inputClasses}
                              />
                            </div>
                            <button
                              type="button"
                              disabled={!canEdit}
                              aria-label={`Remove plugin ${idx}`}
                              onClick={() =>
                                setDraft({
                                  ...draft,
                                  plugins: draft.plugins.filter(
                                    (_, i) => i !== idx
                                  ),
                                })
                              }
                              className="mb-0.5 rounded border border-[#26262A] bg-[#131316] p-1.5 text-[#71717A] hover:text-[#F87171] disabled:opacity-40"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          </div>
                          <div>
                            <label
                              htmlFor={`cfg-plugin-${idx}-config`}
                              className={labelClasses}
                            >
                              Config (JSON object, optional)
                            </label>
                            <textarea
                              id={`cfg-plugin-${idx}-config`}
                              rows={2}
                              disabled={!canEdit}
                              placeholder='{"key": "value"}'
                              value={pl.configText}
                              onChange={(e) => {
                                const next = [...draft.plugins];
                                next[idx] = {
                                  ...next[idx],
                                  configText: e.target.value,
                                };
                                setDraft({ ...draft, plugins: next });
                              }}
                              className={inputClasses}
                            />
                          </div>
                        </div>
                      ))
                    )}
                  </div>
                </section>
              </div>
            </>
          )}
        </form>
      ) : (
        <div className="rounded-xl border border-[#26262A] bg-[#131316] p-5 text-xs text-[#71717A]">
          No active factory.yaml loaded.
        </div>
      )}

      {/* RUNTIME KNOBS SECTION ON CREW VIEW */}
      {showCrew && (knobs.length > 0 || capacity !== null) && (
        <div className={crewTab === "capacity" || crewTab === "all" ? "" : "hidden"}>
        <section
          data-testid="crew-runtime-knobs"
          className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
            <div className="flex items-center gap-2">
              <SlidersHorizontal className="h-4 w-4 text-[#A1A1AA]" />
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Runtime Knobs
              </h3>
            </div>
            <span className="text-xs text-[#71717A]">
              Live operational controls (audited immediately without restart)
            </span>
          </div>

          {knobFeedback && (
            <div className="mt-3 rounded-lg border border-[#34D399]/35 bg-[#34D399]/10 px-3 py-2 text-xs text-[#34D399]">
              {knobFeedback}
            </div>
          )}
          {knobError && (
            <div className="mt-3 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]">
              {knobError}
            </div>
          )}

          <div className="mt-4 grid gap-4 md:grid-cols-3">
            {knobs.map((knob) => {
              const val = knobDrafts[knob.key] ?? knob.value;
              const busy = Boolean(knobBusy[knob.key]);
              const title =
                knob.key === "concurrency"
                  ? "Concurrency"
                  : knob.key === "retro_max_prs_per_week"
                    ? "Retro PR Weekly Cap"
                    : knob.key;

              return (
                <div
                  key={knob.key}
                  className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#0E0E10] p-4"
                >
                  <div>
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs font-semibold text-[#EDEDED]">
                        {title}
                      </span>
                      <span className="font-mono text-sm font-semibold tabular-nums text-[#B4F224]">
                        {val}
                      </span>
                    </div>
                    <p className="mt-1 text-xs text-[#71717A]">
                      {knob.description}
                    </p>
                  </div>

                  <div className="mt-4 space-y-2">
                    <input
                      type="range"
                      aria-label={`${title} slider`}
                      min={knob.min}
                      max={knob.max}
                      step={1}
                      disabled={!isOperator || busy}
                      value={val}
                      onChange={(e) =>
                        setKnobDrafts((prev) => ({
                          ...prev,
                          [knob.key]: Number(e.target.value),
                        }))
                      }
                      className="h-1.5 w-full cursor-pointer accent-[#B4F224] disabled:cursor-not-allowed disabled:opacity-40"
                    />
                    <div className="flex items-center justify-between font-mono text-[10px] tabular-nums text-[#71717A]">
                      <span>min {knob.min}</span>
                      <button
                        type="button"
                        disabled={!isOperator || busy || val === knob.value}
                        onClick={() => void handleApplyKnob(knob)}
                        className="rounded-md bg-[#B4F224] px-2.5 py-1 text-[11px] font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:bg-[#26262A] disabled:text-[#71717A]"
                      >
                        {busy ? "Applying..." : "Apply"}
                      </button>
                      <span>max {knob.max}</span>
                    </div>
                  </div>
                </div>
              );
            })}

            {capacity && (
              <div className="flex flex-col justify-between rounded-xl border border-[#26262A] bg-[#0E0E10] p-4">
                <div>
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-semibold text-[#EDEDED]">
                      Queue Pause Switch
                    </span>
                    <span
                      className={`rounded-full border px-2 py-0.5 font-mono text-[10px] ${
                        capacity.queue_paused
                          ? "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]"
                          : "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                      }`}
                    >
                      {capacity.queue_paused ? "Paused" : "Admitting"}
                    </span>
                  </div>
                  <p className="mt-1 text-xs text-[#71717A]">
                    Pause or resume admitting new sandbox runs without
                    interrupting active steps.
                  </p>
                </div>

                <div className="mt-4">
                  <button
                    type="button"
                    disabled={!isOperator || queueBusy}
                    onClick={() => void handleToggleQueue()}
                    className={`inline-flex w-full items-center justify-center gap-1.5 rounded-lg border px-3 py-2 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-40 ${
                      capacity.queue_paused
                        ? "border-[#34D399]/35 bg-[#34D399]/10 text-[#34D399] hover:bg-[#34D399]/20"
                        : "border-[#FBBF24]/35 bg-[#FBBF24]/10 text-[#FBBF24] hover:bg-[#FBBF24]/20"
                    }`}
                  >
                    {capacity.queue_paused ? (
                      <>
                        <PlayCircle className="h-3.5 w-3.5" />
                        <span>Resume Admission</span>
                      </>
                    ) : (
                      <>
                        <PauseCircle className="h-3.5 w-3.5" />
                        <span>Pause Admission</span>
                      </>
                    )}
                  </button>
                </div>
              </div>
            )}
          </div>
        </section>
        </div>
      )}

      {/* PASSKEYS & SECURITY KEYS */}
      {showSettings && <SecurityKeysPanel principal={principal} />}

      {/* HARD EXCEPTION — STRICTLY READ-ONLY RISK POLICY */}
      {showSettings && cfg && (
        <section
          data-testid="risk-policy-section"
          className="rounded-xl border border-[#FBBF24]/35 bg-[#FBBF24]/[0.04] p-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#FBBF24]/20 pb-3">
            <div className="flex items-center gap-2">
              <ShieldAlert className="h-4 w-4 text-[#FBBF24]" />
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Risk Policy &amp; Protected Paths
              </h3>
            </div>
            <ApplyBadge kind="readonly" />
          </div>
          <p className="mt-3 text-xs text-[#A1A1AA]">
            <strong className="font-semibold text-[#FBBF24]">
              Strictly read-only:
            </strong>{" "}
            <code className="font-mono text-[#EDEDED]">risk_policy</code> cannot
            be edited from the web UI or control-plane API. To change risk
            escalation rules, edit{" "}
            <code className="font-mono text-[#EDEDED]">factory.yaml</code>{" "}
            directly on the host.
          </p>
          <dl className="mt-4 space-y-3 text-xs">
            <div>
              <dt className="text-[#71717A]">Protected Paths</dt>
              <dd className="mt-1.5 flex flex-wrap gap-1.5">
                {(cfg.risk_policy.paths ?? []).length > 0 ? (
                  cfg.risk_policy.paths.map((p) => (
                    <span
                      key={p}
                      className="rounded border border-[#FBBF24]/30 bg-[#0E0E10] px-2 py-0.5 font-mono text-[#FBBF24]"
                    >
                      {p}
                    </span>
                  ))
                ) : (
                  <span className="text-[#52525B]">None configured</span>
                )}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#71717A]">Risky Labels</dt>
              <dd className="font-mono text-[#EDEDED]">
                {(cfg.risk_policy.labels ?? []).join(", ") || "—"}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#71717A]">Max Files / Lines Changed</dt>
              <dd className="font-mono tabular-nums text-[#EDEDED]">
                {cfg.risk_policy.max_files_changed} files /{" "}
                {cfg.risk_policy.max_lines_changed} lines
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-[#71717A]">Honor Agent Risk Flag</dt>
              <dd className="font-mono text-[#EDEDED]">
                {cfg.risk_policy.honor_agent_risk_flag ? "true" : "false"}
              </dd>
            </div>
          </dl>
        </section>
      )}

      {/* Raw Sanitized factory.yaml & factory.lock Panels */}
      {showSettings && (
        <div className="grid gap-6 lg:grid-cols-2">
          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <h3 className="border-b border-[#26262A] pb-2 text-sm font-semibold text-[#EDEDED]">
              Active factory.yaml (Sanitized)
            </h3>
            <pre className="mt-3 max-h-96 overflow-auto rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 font-mono text-xs text-[#A1A1AA]">
              {cfg ? JSON.stringify(cfg, null, 2) : "null"}
            </pre>
          </section>

          <section className="rounded-xl border border-[#26262A] bg-[#131316] p-5">
            <div className="flex items-center justify-between border-b border-[#26262A] pb-2">
              <h3 className="text-sm font-semibold text-[#EDEDED]">
                Active factory.lock
              </h3>
              {lock?.core_version && (
                <span className="font-mono text-xs text-[#38BDF8]">
                  {lock.core_version}
                </span>
              )}
            </div>
            <pre className="mt-3 max-h-96 overflow-auto rounded-lg border border-[#26262A] bg-[#0E0E10] p-3 font-mono text-xs text-[#A1A1AA]">
              {lock ? JSON.stringify(lock, null, 2) : "No lockfile active."}
            </pre>
          </section>
        </div>
      )}
    </div>
  );
}

export default CrewConfigPage;
