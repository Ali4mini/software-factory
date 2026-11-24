import { FormEvent, useEffect, useState } from "react";
import {
  AlertTriangle,
  Bot,
  CheckCircle2,
  Cpu,
  History,
  KeyRound,
  Lock,
  Plug,
  Plus,
  RotateCcw,
  Save,
  ShieldAlert,
  Sliders,
  Terminal,
  Trash2,
} from "lucide-react";
import {
  ConfigResponse,
  ConfigUpdatePayload,
  FactoryConfig,
  ModelTier,
  PluginDecl,
  Principal,
  RoleConfig,
  VerifyCustomCheck,
  fetchConfig,
  updateConfig,
} from "../api/client";

const HARNESS_OPTIONS = ["claude-code", "codex", "opencode", "pi"] as const;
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
    planner: RoleConfig;
    coder: RoleConfig;
    reviewer: RoleConfig;
    release: RoleConfig;
  };
  retro: FactoryConfig["retro"];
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
    preemption: {
      enabled: Boolean(cfg.preemption.enabled),
      poll_interval: formatDurationForInput(cfg.preemption.poll_interval),
      max_load_avg_ratio: cfg.preemption.max_load_avg_ratio ?? 0.85,
      min_free_mem_mb: cfg.preemption.min_free_mem_mb ?? 1024,
      ci_process_patterns_text: (cfg.preemption.ci_process_patterns ?? []).join("\n"),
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

  const normalizeRole = (role: RoleConfig): RoleConfig => ({
    plugin: role.plugin.trim(),
    ...(role.harness ? { harness: role.harness.trim() } : {}),
    ...(role.tiers
      ? {
          tiers: role.tiers.map((t) => ({
            model: t.model.trim(),
            ...(t.harness?.trim() ? { harness: t.harness.trim() } : {}),
          })),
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
      devcontainer_dir: draft.sandbox.devcontainer_dir.trim(),
      ...(draft.sandbox.image?.trim() ? { image: draft.sandbox.image.trim() } : {}),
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
      ...(draft.verify.build.trim() ? { build: draft.verify.build.trim() } : {}),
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
      scan_cron: draft.retro.scan_cron.trim(),
      pr_cron: draft.retro.pr_cron.trim(),
      max_prs_per_week: Number(draft.retro.max_prs_per_week),
      min_occurrences: Number(draft.retro.min_occurrences),
      core_repo: draft.retro.core_repo.trim(),
    },
    preemption: {
      enabled: Boolean(draft.preemption.enabled),
      poll_interval: draft.preemption.poll_interval.trim(),
      max_load_avg_ratio: Number(draft.preemption.max_load_avg_ratio),
      min_free_mem_mb: Number(draft.preemption.min_free_mem_mb),
      ci_process_patterns: splitLines(draft.preemption.ci_process_patterns_text),
      ci_lock_files: splitLines(draft.preemption.ci_lock_files_text),
    },
    plugins,
  };

  return { payload };
}

function ApplyBadge({ kind }: { kind: "immediate" | "mixed" | "restart" | "readonly" }) {
  switch (kind) {
    case "immediate":
      return (
        <span className="rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-[11px] font-medium text-emerald-300">
          Applies to new runs immediately
        </span>
      );
    case "mixed":
      return (
        <span className="rounded-full border border-cyan-500/30 bg-cyan-500/10 px-2 py-0.5 text-[11px] font-medium text-cyan-200">
          Applies to new runs (some fields need restart)
        </span>
      );
    case "restart":
      return (
        <span className="rounded-full border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium text-amber-300">
          Requires core restart
        </span>
      );
    case "readonly":
      return (
        <span className="inline-flex items-center gap-1 rounded-full border border-amber-500/40 bg-amber-500/15 px-2 py-0.5 text-[11px] font-semibold text-amber-200">
          <Lock className="h-3 w-3" />
          Read-only — edit on host
        </span>
      );
  }
}

const inputClasses =
  "mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs text-slate-100 placeholder-slate-500 focus:border-cyan-500 focus:outline-none disabled:cursor-not-allowed disabled:opacity-60";

const labelClasses = "block text-xs font-medium text-slate-300";

export interface CrewConfigPageProps {
  principal?: Principal | null;
}

export function CrewConfigPage({ principal }: CrewConfigPageProps) {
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
    return () => {
      cancelled = true;
    };
  }, []);

  if (loading) {
    return (
      <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-6 text-sm text-slate-400">
        Loading active configuration...
      </div>
    );
  }

  if (loadError) {
    return (
      <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm text-rose-200">
        {loadError}
      </div>
    );
  }

  const cfg = data?.config ?? null;
  const lock = data?.lock ?? null;
  const ports = data?.ports ?? null;
  const gitSigning = data?.git_signing ?? (cfg?.git?.signing ? {
    enabled: Boolean(cfg.git.signing.enabled),
    method: cfg.git.signing.method,
    sign_tags: cfg.git.signing.sign_tags ?? true,
    key_configured: false,
  } : null);
  const serverReadOnly = Boolean(data?.read_only);
  const isViewerOnly =
    principal !== undefined &&
    principal !== null &&
    principal.role !== "operator" &&
    principal.role !== "admin";
  const canEdit = !serverReadOnly && !isViewerOnly;

  const handleReset = () => {
    if (cfg) {
      setDraft(configToDraft(cfg));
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

  const addTier = (roleKey: EditableAgentRoleKey) => {
    updateAgentRole(roleKey, (role) => ({
      ...role,
      tiers: [...(role.tiers ?? []), { model: "" }],
    }));
  };

  const removeTier = (roleKey: EditableAgentRoleKey, tierIdx: number) => {
    updateAgentRole(roleKey, (role) => ({
      ...role,
      tiers: (role.tiers ?? []).filter((_, idx) => idx !== tierIdx),
    }));
  };

  return (
    <div className="space-y-6">
      {/* Configuration Overview & Apply Semantics Banner */}
      <div className="rounded-xl border border-cyan-500/30 bg-cyan-500/10 px-4 py-3 text-xs text-cyan-100">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-sm font-semibold">
            <Sliders className="h-4 w-4 shrink-0 text-cyan-300" />
            <span>Live factory.yaml Configuration</span>
          </div>
          {serverReadOnly && (
            <span className="rounded bg-amber-500/20 px-2 py-0.5 font-mono text-[11px] text-amber-200">
              Server running in read-only config mode
            </span>
          )}
          {!serverReadOnly && isViewerOnly && (
            <span className="rounded bg-amber-500/20 px-2 py-0.5 font-mono text-[11px] text-amber-200">
              Operator role required to save changes
            </span>
          )}
        </div>
        <p className="mt-1.5 text-cyan-100/90">
          Edits are validated against the <code className="font-mono">factory.yaml</code> schema
          and persisted atomically.{" "}
          <strong className="text-emerald-300">Applies to new runs immediately:</strong>{" "}
          <code className="font-mono">crew</code>, <code className="font-mono">verify</code>,{" "}
          <code className="font-mono">sandbox</code>,{" "}
          <code className="font-mono">project</code> labels &amp; branch settings,{" "}
          <code className="font-mono">retro</code> model/caps, and{" "}
          <code className="font-mono">preemption</code> thresholds.{" "}
          <strong className="text-amber-300">Requires core restart:</strong>{" "}
          <code className="font-mono">plugins</code>,{" "}
          <code className="font-mono">project.name</code> /{" "}
          <code className="font-mono">project.repo</code>,{" "}
          <code className="font-mono">retro.enabled</code> /{" "}
          <code className="font-mono">retro.plugin</code> / cron schedules, and{" "}
          <code className="font-mono">preemption.enabled</code> /{" "}
          <code className="font-mono">preemption.poll_interval</code>.
        </p>
      </div>

      {ports && (
        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-slate-100">
              Factory Host Ports
            </h3>
            <span className="text-xs text-slate-400">
              Non-secret host bindings for this factory stack
            </span>
          </div>
          <dl className="mt-3 grid gap-3 sm:grid-cols-2 text-xs">
            <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-slate-400">Core API</dt>
              <dd className="mt-1 flex items-baseline justify-between gap-2 font-mono">
                <span className="font-semibold text-cyan-300">
                  {ports.bind_addr || (ports.core_port ? `127.0.0.1:${ports.core_port}` : "—")}
                </span>
                {ports.core_port !== undefined && (
                  <span className="rounded bg-slate-800 px-2 py-0.5 text-[11px] text-slate-200">
                    port {ports.core_port}
                  </span>
                )}
              </dd>
            </div>
            <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-slate-400">Dashboard</dt>
              <dd className="mt-1 flex items-baseline justify-between gap-2 font-mono">
                <span className="font-semibold text-emerald-300">
                  {ports.dashboard_addr ||
                    (ports.dashboard_port ? `127.0.0.1:${ports.dashboard_port}` : "—")}
                </span>
                {ports.dashboard_port !== undefined && (
                  <span className="rounded bg-slate-800 px-2 py-0.5 text-[11px] text-slate-200">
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
          {/* Sticky Action Bar */}
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-900/80 px-4 py-3">
            <div className="text-xs text-slate-300">
              All changes are recorded as <code className="font-mono text-cyan-300">config_updated</code>{" "}
              audit events. <code className="font-mono text-amber-300">risk_policy</code> is locked to host edits only.
            </div>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={handleReset}
                disabled={!canEdit || saving}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                Reset
              </button>
              <button
                type="submit"
                disabled={!canEdit || saving}
                className="inline-flex items-center gap-1.5 rounded-lg bg-cyan-500 px-4 py-1.5 text-xs font-semibold text-slate-950 hover:bg-cyan-400 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Save className="h-3.5 w-3.5" />
                {saving ? "Saving..." : "Save Configuration"}
              </button>
            </div>
          </div>

          {saveError && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
            >
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-rose-400" />
              <div>
                <div className="font-semibold text-rose-100">
                  Configuration update rejected
                </div>
                <div className="mt-0.5 font-mono">{saveError}</div>
              </div>
            </div>
          )}

          {saveSuccess && (
            <div
              role="status"
              className="space-y-2 rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-100"
            >
              <div className="flex items-center gap-2 font-semibold text-emerald-200">
                <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-400" />
                <span>
                  Configuration saved to factory.yaml
                  {saveSuccess.changedSections.length > 0
                    ? ` (${saveSuccess.changedSections.join(", ")})`
                    : " (no changes)"}
                </span>
              </div>
              {saveSuccess.restartRequired.length > 0 && (
                <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-amber-200">
                  <strong>Core restart required</strong> for:{" "}
                  <code className="font-mono">
                    {saveSuccess.restartRequired.join(", ")}
                  </code>
                </div>
              )}
            </div>
          )}

          {/* 1. Project Section */}
          <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
              <h3 className="text-sm font-semibold text-slate-100">
                Project Configuration
              </h3>
              <ApplyBadge kind="mixed" />
            </div>
            <div className="mt-4 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <div>
                <label htmlFor="cfg-project-name" className={labelClasses}>
                  Project Name <span className="text-amber-300">(restart required)</span>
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
                  Repository <span className="text-amber-300">(restart required)</span>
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
                <label htmlFor="cfg-project-default-branch" className={labelClasses}>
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
                      project: { ...draft.project, default_branch: e.target.value },
                    })
                  }
                  className={inputClasses}
                />
              </div>
              <div>
                <label htmlFor="cfg-project-branch-prefix" className={labelClasses}>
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
                      project: { ...draft.project, branch_prefix: e.target.value },
                    })
                  }
                  className={inputClasses}
                />
              </div>
              <div>
                <label htmlFor="cfg-project-trigger-label" className={labelClasses}>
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
                      project: { ...draft.project, trigger_label: e.target.value },
                    })
                  }
                  className={inputClasses}
                />
              </div>
              <div>
                <label htmlFor="cfg-project-waiting-label" className={labelClasses}>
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
                      project: { ...draft.project, waiting_label: e.target.value },
                    })
                  }
                  className={inputClasses}
                />
              </div>
              <div>
                <label htmlFor="cfg-project-risky-label" className={labelClasses}>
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
                      project: { ...draft.project, risky_label: e.target.value },
                    })
                  }
                  className={inputClasses}
                />
              </div>
            </div>
            <dl className="mt-4 text-xs">
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
                <dt className="flex items-center gap-1.5 text-slate-400">
                  <KeyRound className="h-3.5 w-3.5 text-cyan-400" />
                  Git Commit Signing
                </dt>
                <dd className="mt-1.5 flex flex-wrap items-center gap-2 font-mono text-xs">
                  {gitSigning?.enabled ? (
                    <>
                      <span className="rounded border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 text-emerald-300">
                        enabled
                      </span>
                      {gitSigning.method && (
                        <span className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-slate-200">
                          method: {gitSigning.method}
                        </span>
                      )}
                      <span className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-slate-200">
                        sign_tags: {gitSigning.sign_tags ? "true" : "false"}
                      </span>
                      <span
                        className={
                          gitSigning.key_configured
                            ? "rounded border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-emerald-200"
                            : "rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-rose-200"
                        }
                      >
                        {gitSigning.key_configured ? "key configured" : "key missing"}
                      </span>
                    </>
                  ) : (
                    <span className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-slate-400">
                      disabled
                    </span>
                  )}
                </dd>
              </div>
            </dl>
          </section>

          {/* 2. Crew Roles & Model Tiers */}
          <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
              <div className="flex items-center gap-2">
                <Bot className="h-4 w-4 text-cyan-400" />
                <h3 className="text-sm font-semibold text-slate-100">
                  Crew Roles &amp; Model Tiers
                </h3>
              </div>
              <ApplyBadge kind="immediate" />
            </div>

            <div className="mt-4 max-w-xs">
              <label htmlFor="cfg-crew-max-rounds" className={labelClasses}>
                Max Rounds Per Tier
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
                className={inputClasses}
              />
            </div>

            <div className="mt-4 grid gap-4 md:grid-cols-2">
              {(["planner", "coder", "reviewer"] as const).map((roleKey) => {
                const role = draft.crew[roleKey];
                const tiers = role.tiers ?? [];
                return (
                  <div
                    key={roleKey}
                    className="rounded-xl border border-slate-800 bg-slate-950/60 p-4"
                  >
                    <h4 className="font-mono text-sm font-semibold text-slate-100">
                      {roleKey}
                    </h4>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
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
                          value={role.harness ?? ""}
                          onChange={(e) =>
                            updateAgentRole(roleKey, (prev) => ({
                              ...prev,
                              harness: e.target.value,
                            }))
                          }
                          className={inputClasses}
                        >
                          {HARNESS_OPTIONS.map((h) => (
                            <option key={h} value={h}>
                              {h}
                            </option>
                          ))}
                        </select>
                      </div>
                    </div>

                    <div className="mt-3 space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-medium text-slate-400">
                          Escalation Tiers
                        </span>
                        <button
                          type="button"
                          disabled={!canEdit}
                          onClick={() => addTier(roleKey)}
                          className="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-[11px] text-cyan-300 hover:bg-slate-800 disabled:opacity-50"
                        >
                          <Plus className="h-3 w-3" />
                          Add Tier
                        </button>
                      </div>
                      {tiers.map((tier, idx) => (
                        <div
                          key={idx}
                          className="grid grid-cols-[1fr_auto_auto] items-end gap-2"
                        >
                          <div>
                            <label
                              htmlFor={`cfg-crew-${roleKey}-tier-${idx}-model`}
                              className="block text-[11px] text-slate-400"
                            >
                              T{idx} Model
                            </label>
                            <input
                              id={`cfg-crew-${roleKey}-tier-${idx}-model`}
                              type="text"
                              disabled={!canEdit}
                              value={tier.model}
                              onChange={(e) =>
                                updateTier(roleKey, idx, { model: e.target.value })
                              }
                              className={inputClasses}
                            />
                          </div>
                          <div>
                            <label
                              htmlFor={`cfg-crew-${roleKey}-tier-${idx}-harness`}
                              className="block text-[11px] text-slate-400"
                            >
                              Harness Override
                            </label>
                            <select
                              id={`cfg-crew-${roleKey}-tier-${idx}-harness`}
                              disabled={!canEdit}
                              value={tier.harness ?? ""}
                              onChange={(e) =>
                                updateTier(roleKey, idx, {
                                  harness: e.target.value || undefined,
                                })
                              }
                              className={inputClasses}
                            >
                              <option value="">(role default)</option>
                              {HARNESS_OPTIONS.map((h) => (
                                <option key={h} value={h}>
                                  {h}
                                </option>
                              ))}
                            </select>
                          </div>
                          <button
                            type="button"
                            disabled={!canEdit || tiers.length <= 1}
                            aria-label={`Remove ${roleKey} tier ${idx}`}
                            onClick={() => removeTier(roleKey, idx)}
                            className="mb-0.5 rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-400 hover:text-rose-300 disabled:opacity-40"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      ))}
                    </div>
                  </div>
                );
              })}

              {/* Release Role */}
              <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-4">
                <h4 className="font-mono text-sm font-semibold text-slate-100">
                  release
                </h4>
                <div className="mt-3 space-y-3">
                  <div>
                    <label htmlFor="cfg-crew-release-plugin" className={labelClasses}>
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
                  <label className="flex items-center gap-2 text-xs text-slate-200">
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
                      className="rounded border-slate-700 bg-slate-950 text-cyan-500"
                    />
                    Auto-merge low-risk verified PRs
                  </label>
                </div>
              </div>
            </div>
          </section>

          {/* 3. Verify Commands & 4. Sandbox Limits */}
          <div className="grid gap-6 lg:grid-cols-2">
            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
                <div className="flex items-center gap-2">
                  <Terminal className="h-4 w-4 text-emerald-400" />
                  <h3 className="text-sm font-semibold text-slate-100">
                    Verify Commands
                  </h3>
                </div>
                <ApplyBadge kind="immediate" />
              </div>
              <div className="mt-4 space-y-3">
                <div>
                  <label htmlFor="cfg-verify-build" className={labelClasses}>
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
                    <span className="text-xs font-medium text-slate-400">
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
                      className="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-[11px] text-cyan-300 hover:bg-slate-800 disabled:opacity-50"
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
                            next[idx] = { ...next[idx], name: e.target.value };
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
                            next[idx] = { ...next[idx], command: e.target.value };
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
                          className="mb-0.5 rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-400 hover:text-rose-300 disabled:opacity-40"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    ))}
                  </div>
                </div>
              </div>
            </section>

            {/* 4. Sandbox Section */}
            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
                <div className="flex items-center gap-2">
                  <Cpu className="h-4 w-4 text-cyan-400" />
                  <h3 className="text-sm font-semibold text-slate-100">
                    Sandbox Limits &amp; Timeouts
                  </h3>
                </div>
                <ApplyBadge kind="immediate" />
              </div>
              <div className="mt-4 grid gap-3 sm:grid-cols-2">
                <div>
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
                        sandbox: { ...draft.sandbox, cpu_limit: e.target.value },
                      })
                    }
                    className={inputClasses}
                  />
                </div>
                <div>
                  <label htmlFor="cfg-sandbox-memory" className={labelClasses}>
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
                <div>
                  <label htmlFor="cfg-sandbox-io-weight" className={labelClasses}>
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
                  <label htmlFor="cfg-sandbox-timeout" className={labelClasses}>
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
                  <label htmlFor="cfg-sandbox-devcontainer" className={labelClasses}>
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
                  <label htmlFor="cfg-sandbox-workdir" className={labelClasses}>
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
                        sandbox: { ...draft.sandbox, work_dir: e.target.value },
                      })
                    }
                    className={inputClasses}
                  />
                </div>
                <div>
                  <label htmlFor="cfg-sandbox-image" className={labelClasses}>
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
                        sandbox: { ...draft.sandbox, image: e.target.value },
                      })
                    }
                    className={inputClasses}
                  />
                </div>
                <div>
                  <label htmlFor="cfg-sandbox-oauth" className={labelClasses}>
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

          {/* 5. Retro & 6. Preemption */}
          <div className="grid gap-6 lg:grid-cols-2">
            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
                <div className="flex items-center gap-2">
                  <History className="h-4 w-4 text-cyan-400" />
                  <h3 className="text-sm font-semibold text-slate-100">
                    Retro Configuration
                  </h3>
                </div>
                <ApplyBadge kind="mixed" />
              </div>
              <div className="mt-4 space-y-3">
                <label className="flex items-center gap-2 text-xs text-slate-200">
                  <input
                    id="cfg-retro-enabled"
                    type="checkbox"
                    disabled={!canEdit}
                    checked={draft.retro.enabled}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        retro: { ...draft.retro, enabled: e.target.checked },
                      })
                    }
                    className="rounded border-slate-700 bg-slate-950 text-cyan-500"
                  />
                  Enable Retro Agent <span className="text-amber-300">(restart)</span>
                </label>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div>
                    <label htmlFor="cfg-retro-plugin" className={labelClasses}>
                      Plugin <span className="text-amber-300">(restart)</span>
                    </label>
                    <input
                      id="cfg-retro-plugin"
                      type="text"
                      disabled={!canEdit}
                      value={draft.retro.plugin}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          retro: { ...draft.retro, plugin: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-harness" className={labelClasses}>
                      Harness
                    </label>
                    <select
                      id="cfg-retro-harness"
                      disabled={!canEdit}
                      value={draft.retro.harness}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          retro: { ...draft.retro, harness: e.target.value },
                        })
                      }
                      className={inputClasses}
                    >
                      {HARNESS_OPTIONS.map((h) => (
                        <option key={h} value={h}>
                          {h}
                        </option>
                      ))}
                    </select>
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-model" className={labelClasses}>
                      Model
                    </label>
                    <input
                      id="cfg-retro-model"
                      type="text"
                      disabled={!canEdit}
                      value={draft.retro.model}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          retro: { ...draft.retro, model: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-core-repo" className={labelClasses}>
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
                          retro: { ...draft.retro, core_repo: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-scan-cron" className={labelClasses}>
                      Scan Cron <span className="text-amber-300">(restart)</span>
                    </label>
                    <input
                      id="cfg-retro-scan-cron"
                      type="text"
                      disabled={!canEdit}
                      value={draft.retro.scan_cron}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          retro: { ...draft.retro, scan_cron: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-pr-cron" className={labelClasses}>
                      PR Cron <span className="text-amber-300">(restart)</span>
                    </label>
                    <input
                      id="cfg-retro-pr-cron"
                      type="text"
                      disabled={!canEdit}
                      value={draft.retro.pr_cron}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          retro: { ...draft.retro, pr_cron: e.target.value },
                        })
                      }
                      className={inputClasses}
                    />
                  </div>
                  <div>
                    <label htmlFor="cfg-retro-max-prs" className={labelClasses}>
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
                    <label htmlFor="cfg-retro-min-occ" className={labelClasses}>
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
            </section>

            {/* 6. Preemption Section */}
            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
                <h3 className="text-sm font-semibold text-slate-100">
                  Preemption Thresholds
                </h3>
                <ApplyBadge kind="mixed" />
              </div>
              <div className="mt-4 space-y-3">
                <label className="flex items-center gap-2 text-xs text-slate-200">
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
                    className="rounded border-slate-700 bg-slate-950 text-cyan-500"
                  />
                  Enable Host Preemption <span className="text-amber-300">(restart)</span>
                </label>
                <div className="grid gap-3 sm:grid-cols-3">
                  <div>
                    <label
                      htmlFor="cfg-preemption-poll-interval"
                      className={labelClasses}
                    >
                      Poll Interval <span className="text-amber-300">(restart)</span>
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
                    <label htmlFor="cfg-preemption-load" className={labelClasses}>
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
                    <label htmlFor="cfg-preemption-mem" className={labelClasses}>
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
                  <label htmlFor="cfg-preemption-ci-procs" className={labelClasses}>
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
                  <label htmlFor="cfg-preemption-ci-locks" className={labelClasses}>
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
          </div>

          {/* 7. Plugins Section */}
          <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
              <div className="flex items-center gap-2">
                <Plug className="h-4 w-4 text-amber-300" />
                <h3 className="text-sm font-semibold text-slate-100">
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
                  className="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-900 px-2 py-0.5 text-[11px] text-cyan-300 hover:bg-slate-800 disabled:opacity-50"
                >
                  <Plus className="h-3 w-3" />
                  Add Plugin
                </button>
              </div>
            </div>
            <div className="mt-4 space-y-3">
              {draft.plugins.length === 0 ? (
                <div className="text-xs text-slate-500">
                  No plugins declared in factory.yaml.
                </div>
              ) : (
                draft.plugins.map((pl, idx) => (
                  <div
                    key={idx}
                    className="rounded-lg border border-slate-800 bg-slate-950/60 p-3 space-y-2.5"
                  >
                    <div className="grid gap-3 sm:grid-cols-[1fr_2fr_auto] items-end">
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
                            next[idx] = { ...next[idx], name: e.target.value };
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
                            next[idx] = { ...next[idx], source: e.target.value };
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
                            plugins: draft.plugins.filter((_, i) => i !== idx),
                          })
                        }
                        className="mb-0.5 rounded border border-slate-700 bg-slate-900 p-1.5 text-slate-400 hover:text-rose-300 disabled:opacity-40"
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
        </form>
      ) : (
        <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-5 text-sm text-slate-400">
          No active factory.yaml loaded.
        </div>
      )}

      {/* HARD EXCEPTION — STRICTLY READ-ONLY RISK POLICY */}
      {cfg && (
        <section
          data-testid="risk-policy-section"
          className="rounded-xl border border-amber-500/40 bg-amber-500/5 p-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/20 pb-3">
            <div className="flex items-center gap-2">
              <ShieldAlert className="h-4 w-4 text-amber-400" />
              <h3 className="text-sm font-semibold text-amber-100">
                Risk Policy &amp; Protected Paths
              </h3>
            </div>
            <ApplyBadge kind="readonly" />
          </div>
          <p className="mt-3 text-xs text-amber-200/90">
            <strong className="font-semibold">Strictly read-only:</strong>{" "}
            <code className="font-mono">risk_policy</code> cannot be edited from the web
            UI or control-plane API. To change risk escalation rules, edit{" "}
            <code className="font-mono">factory.yaml</code> directly on the host.
          </p>
          <dl className="mt-4 space-y-3 text-xs">
            <div>
              <dt className="text-slate-400">Protected Paths</dt>
              <dd className="mt-1.5 flex flex-wrap gap-1.5">
                {(cfg.risk_policy.paths ?? []).length > 0 ? (
                  cfg.risk_policy.paths.map((p) => (
                    <span
                      key={p}
                      className="rounded border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 font-mono text-amber-200"
                    >
                      {p}
                    </span>
                  ))
                ) : (
                  <span className="text-slate-500">None configured</span>
                )}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-slate-400">Risky Labels</dt>
              <dd className="font-mono text-slate-200">
                {(cfg.risk_policy.labels ?? []).join(", ") || "—"}
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-slate-400">Max Files / Lines Changed</dt>
              <dd className="font-mono text-slate-200">
                {cfg.risk_policy.max_files_changed} files /{" "}
                {cfg.risk_policy.max_lines_changed} lines
              </dd>
            </div>
            <div className="flex justify-between gap-2">
              <dt className="text-slate-400">Honor Agent Risk Flag</dt>
              <dd className="font-mono text-slate-200">
                {cfg.risk_policy.honor_agent_risk_flag ? "true" : "false"}
              </dd>
            </div>
          </dl>
        </section>
      )}

      {/* Raw Sanitized factory.yaml & factory.lock Panels */}
      <div className="grid gap-6 lg:grid-cols-2">
        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <h3 className="border-b border-slate-800/80 pb-2 text-sm font-semibold text-slate-100">
            Active factory.yaml (Sanitized)
          </h3>
          <pre className="mt-3 max-h-96 overflow-auto rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-xs text-slate-300">
            {cfg ? JSON.stringify(cfg, null, 2) : "null"}
          </pre>
        </section>

        <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
          <div className="flex items-center justify-between border-b border-slate-800/80 pb-2">
            <h3 className="text-sm font-semibold text-slate-100">
              Active factory.lock
            </h3>
            {lock?.core_version && (
              <span className="font-mono text-xs text-cyan-300">
                {lock.core_version}
              </span>
            )}
          </div>
          <pre className="mt-3 max-h-96 overflow-auto rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-xs text-slate-300">
            {lock ? JSON.stringify(lock, null, 2) : "No lockfile active."}
          </pre>
        </section>
      </div>
    </div>
  );
}

export default CrewConfigPage;
