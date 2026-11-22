import { useEffect, useState } from "react";
import { CheckCircle2, Lock, Plug, ShieldAlert } from "lucide-react";
import { PluginInfo, fetchPlugins } from "../api/client";

export function PluginsPage() {
  const [plugins, setPlugins] = useState<PluginInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    fetchPlugins()
      .then((res) => {
        if (!cancelled) {
          setPlugins(res.plugins ?? []);
          setError(null);
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setError(err instanceof Error ? err.message : "Failed to load plugins");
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
        Loading installed plugins...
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

  return (
    <div className="space-y-6">
      <div className="flex items-center gap-3 rounded-xl border border-slate-800 bg-slate-900/60 px-4 py-3 text-xs text-slate-300">
        <Lock className="h-4 w-4 shrink-0 text-cyan-400" />
        <span>
          Read-only installed plugin inventory. Versions, digests, and permissions are pinned via{" "}
          <code className="font-mono text-cyan-300">factory.lock</code>. Secret values are never exposed.
        </span>
      </div>

      {plugins.length === 0 ? (
        <div className="rounded-xl border border-slate-800 bg-slate-900/50 p-8 text-center text-sm text-slate-400">
          No plugins registered.
        </div>
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          {plugins.map((plugin) => {
            const healthy = Boolean(plugin.health?.ok);
            const network = plugin.permissions?.network ?? [];
            const secrets = plugin.permissions?.secrets ?? [];
            const filesystem = plugin.permissions?.filesystem || "none";

            return (
              <article
                key={plugin.name}
                className="rounded-xl border border-slate-800/90 bg-slate-900/50 p-5"
              >
                <div className="flex flex-wrap items-start justify-between gap-2 border-b border-slate-800/80 pb-3">
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Plug className="h-4 w-4 text-cyan-400" />
                      <h3 className="font-mono text-base font-semibold text-slate-100">
                        {plugin.name}
                      </h3>
                      <span
                        className={`rounded px-2 py-0.5 font-mono text-[10px] uppercase tracking-wider ${
                          plugin.builtin
                            ? "border border-slate-700 bg-slate-800 text-slate-300"
                            : "border border-cyan-500/30 bg-cyan-500/10 text-cyan-300"
                        }`}
                      >
                        {plugin.builtin ? "built-in" : "external"}
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-slate-400">
                      {plugin.version && <span>v{plugin.version}</span>}
                      {plugin.api && <span>api: {plugin.api}</span>}
                      <span>{plugin.started ? "started" : "stopped"}</span>
                    </div>
                  </div>

                  <span
                    className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium ${
                      healthy
                        ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-300"
                        : "border-rose-500/40 bg-rose-500/10 text-rose-300"
                    }`}
                  >
                    {healthy ? (
                      <CheckCircle2 className="h-3.5 w-3.5" />
                    ) : (
                      <ShieldAlert className="h-3.5 w-3.5" />
                    )}
                    <span>{healthy ? "OK" : "Degraded"}</span>
                  </span>
                </div>

                {(plugin.health?.detail || plugin.health?.error) && (
                  <p
                    className={`mt-2.5 text-xs ${
                      healthy ? "text-slate-400" : "text-rose-300"
                    }`}
                  >
                    {plugin.health.error || plugin.health.detail}
                  </p>
                )}

                <dl className="mt-4 space-y-3 text-xs">
                  <div>
                    <dt className="text-slate-400">Capabilities (provides)</dt>
                    <dd className="mt-1 flex flex-wrap gap-1.5">
                      {(plugin.provides ?? []).length > 0 ? (
                        plugin.provides.map((cap, idx) => (
                          <span
                            key={idx}
                            className="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-slate-200"
                          >
                            {cap.kind}
                            {cap.role ? `:${cap.role}` : ""}
                          </span>
                        ))
                      ) : (
                        <span className="text-slate-500">None</span>
                      )}
                    </dd>
                  </div>

                  <div>
                    <dt className="text-slate-400">Hooks</dt>
                    <dd className="mt-1 flex flex-wrap gap-1.5">
                      {(plugin.hooks ?? []).length > 0 ? (
                        plugin.hooks.map((hook) => (
                          <span
                            key={hook}
                            className="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-slate-300"
                          >
                            {hook}
                          </span>
                        ))
                      ) : (
                        <span className="text-slate-500">None</span>
                      )}
                    </dd>
                  </div>

                  <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-3 space-y-1.5">
                    <div className="font-medium text-slate-300">
                      Declared Permissions
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-slate-400">Network</span>
                      <span className="font-mono text-slate-200">
                        {network.length > 0 ? network.join(", ") : "none"}
                      </span>
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-slate-400">Secret Names</span>
                      <span className="font-mono text-amber-200">
                        {secrets.length > 0 ? secrets.join(", ") : "none"}
                      </span>
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-slate-400">Filesystem</span>
                      <span className="font-mono text-slate-200">{filesystem}</span>
                    </div>
                  </div>

                  {(plugin.source || plugin.manifest_sha256 || plugin.image_digest) && (
                    <div className="space-y-1 font-mono text-[11px] text-slate-400">
                      {plugin.source && (
                        <div className="truncate">source: {plugin.source}</div>
                      )}
                      {plugin.commit && <div>commit: {plugin.commit}</div>}
                      {plugin.image_digest && (
                        <div className="truncate">digest: {plugin.image_digest}</div>
                      )}
                      {plugin.manifest_sha256 && (
                        <div className="truncate">
                          manifest: <span>{plugin.manifest_sha256}</span>
                        </div>
                      )}
                    </div>
                  )}
                </dl>
              </article>
            );
          })}
        </div>
      )}
    </div>
  );
}

export default PluginsPage;
