import { useEffect, useState } from "react";
import { Bot, KeyRound, Lock, ShieldAlert, Terminal, Wrench } from "lucide-react";
import { ConfigResponse, RoleConfig, fetchConfig } from "../api/client";

function RoleCard({ title, role }: { title: string; role: RoleConfig }) {
  return (
    <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-4">
      <div className="flex items-center justify-between gap-2">
        <h4 className="font-mono text-sm font-semibold text-slate-100">{title}</h4>
        <span className="rounded bg-slate-800 px-2 py-0.5 font-mono text-[11px] text-cyan-300">
          {role.plugin}
        </span>
      </div>
      <dl className="mt-3 space-y-1.5 text-xs">
        {role.harness && (
          <div className="flex justify-between gap-2">
            <dt className="text-slate-400">Harness</dt>
            <dd className="font-mono text-slate-200">{role.harness}</dd>
          </div>
        )}
        {role.auto_merge !== undefined && (
          <div className="flex justify-between gap-2">
            <dt className="text-slate-400">Auto-merge</dt>
            <dd className="font-mono text-slate-200">
              {role.auto_merge ? `enabled (${role.merge_method || "squash"})` : "disabled"}
            </dd>
          </div>
        )}
        {role.tiers && role.tiers.length > 0 && (
          <div className="pt-1">
            <dt className="text-slate-400">Escalation Tiers</dt>
            <dd className="mt-1.5 flex flex-wrap gap-1.5">
              {role.tiers.map((tier, idx) => (
                <span
                  key={idx}
                  className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 font-mono text-[11px] text-slate-200"
                >
                  <span>T{idx}:</span> <span>{tier.model}</span>
                  {tier.harness ? ` (${tier.harness})` : ""}
                </span>
              ))}
            </dd>
          </div>
        )}
      </dl>
    </div>
  );
}

export function CrewConfigPage() {
  const [data, setData] = useState<ConfigResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    fetchConfig()
      .then((res) => {
        if (!cancelled) {
          setData(res);
          setError(null);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setError(err instanceof Error ? err.message : "Failed to load active config");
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

  if (error) {
    return (
      <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm text-rose-200">
        {error}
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

  return (
    <div className="space-y-6">
      {/* Strict Read-Only Banner */}
      <div className="flex items-center gap-3 rounded-xl border border-cyan-500/30 bg-cyan-500/10 px-4 py-3 text-sm text-cyan-100">
        <Lock className="h-4 w-4 shrink-0 text-cyan-300" />
        <div>
          <span className="font-semibold">
            Read-only — change via PR to project repo
          </span>
          <span className="ml-2 text-xs text-cyan-200/80">
            Active factory.yaml and factory.lock are sanitized and immutable from the dashboard.
          </span>
        </div>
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

      {cfg ? (
        <>
          {/* Project Summary */}
          <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
            <h3 className="text-sm font-semibold text-slate-100">Project Configuration</h3>
            <dl className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4 text-xs">
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
                <dt className="text-slate-400">Project Name</dt>
                <dd className="mt-1 font-mono font-semibold text-slate-100">
                  {cfg.project.name}
                </dd>
              </div>
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
                <dt className="text-slate-400">Repository</dt>
                <dd className="mt-1 font-mono font-semibold text-cyan-300">
                  {cfg.project.repo}
                </dd>
              </div>
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
                <dt className="text-slate-400">Default Branch / Prefix</dt>
                <dd className="mt-1 font-mono text-slate-200">
                  {cfg.project.default_branch} · {cfg.project.branch_prefix}
                </dd>
              </div>
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3">
                <dt className="text-slate-400">Issue Labels</dt>
                <dd className="mt-1 font-mono text-slate-200">
                  {cfg.project.trigger_label} / {cfg.project.waiting_label} /{" "}
                  {cfg.project.risky_label}
                </dd>
              </div>
              <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3 sm:col-span-2 lg:col-span-4">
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

          {/* Crew Agents & Escalation Tiers */}
          <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800/80 pb-3">
              <div className="flex items-center gap-2">
                <Bot className="h-4 w-4 text-cyan-400" />
                <h3 className="text-sm font-semibold text-slate-100">
                  Crew Roles & Model Tiers
                </h3>
              </div>
              <span className="font-mono text-xs text-slate-400">
                max_rounds_per_tier: {cfg.crew.max_rounds_per_tier}
              </span>
            </div>
            <div className="mt-4 grid gap-4 md:grid-cols-2">
              <RoleCard title="planner" role={cfg.crew.planner} />
              <RoleCard title="coder" role={cfg.crew.coder} />
              <RoleCard title="reviewer" role={cfg.crew.reviewer} />
              <RoleCard title="release" role={cfg.crew.release} />
            </div>
          </section>

          {/* Risk Policy & Verify Commands */}
          <div className="grid gap-6 lg:grid-cols-2">
            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex items-center gap-2 border-b border-slate-800/80 pb-3">
                <ShieldAlert className="h-4 w-4 text-amber-400" />
                <h3 className="text-sm font-semibold text-slate-100">
                  Risk Rules & Protected Paths
                </h3>
              </div>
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

            <section className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5">
              <div className="flex items-center gap-2 border-b border-slate-800/80 pb-3">
                <Terminal className="h-4 w-4 text-emerald-400" />
                <h3 className="text-sm font-semibold text-slate-100">
                  Verify Commands & Retro Config
                </h3>
              </div>
              <dl className="mt-4 space-y-2.5 text-xs">
                {cfg.verify.build && (
                  <div className="rounded border border-slate-800 bg-slate-950/60 p-2">
                    <dt className="text-slate-400">build</dt>
                    <dd className="mt-0.5 font-mono text-slate-200">
                      {cfg.verify.build}
                    </dd>
                  </div>
                )}
                <div className="rounded border border-slate-800 bg-slate-950/60 p-2">
                  <dt className="text-slate-400">test</dt>
                  <dd className="mt-0.5 font-mono text-slate-200">
                    {cfg.verify.test}
                  </dd>
                </div>
                <div className="rounded border border-slate-800 bg-slate-950/60 p-2">
                  <dt className="text-slate-400">lint</dt>
                  <dd className="mt-0.5 font-mono text-slate-200">
                    {cfg.verify.lint}
                  </dd>
                </div>
                {(cfg.verify.custom ?? []).map((chk) => (
                  <div
                    key={chk.name}
                    className="rounded border border-slate-800 bg-slate-950/60 p-2"
                  >
                    <dt className="text-slate-400">custom: {chk.name}</dt>
                    <dd className="mt-0.5 font-mono text-slate-200">
                      {chk.command}
                    </dd>
                  </div>
                ))}

                <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-slate-800/80 pt-3">
                  <span className="inline-flex items-center gap-1.5 text-slate-400">
                    <Wrench className="h-3.5 w-3.5" />
                    Retro ({cfg.retro.enabled ? "enabled" : "disabled"})
                  </span>
                  <span className="font-mono text-slate-200">
                    scan: {cfg.retro.scan_cron} · pr: {cfg.retro.pr_cron} · cap:{" "}
                    {cfg.retro.max_prs_per_week}/wk
                  </span>
                </div>
              </dl>
            </section>
          </div>
        </>
      ) : (
        <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-5 text-sm text-slate-400">
          No active factory.yaml loaded.
        </div>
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
