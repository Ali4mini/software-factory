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
          setError(
            err instanceof Error ? err.message : "Failed to load plugins"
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
      <div className="rounded-xl border border-[#26262A] bg-[#131316] p-6 font-mono text-xs text-[#71717A]">
        Loading installed plugins...
      </div>
    );
  }

  if (error) {
    return (
      <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 p-6 text-xs text-[#F87171]">
        {error}
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div className="flex items-center gap-3 rounded-xl border border-[#26262A] bg-[#131316] px-4 py-3 text-xs text-[#A1A1AA]">
        <Lock className="h-4 w-4 shrink-0 text-[#71717A]" />
        <span>
          Read-only installed plugin inventory. Versions, digests, and
          permissions are pinned via{" "}
          <code className="rounded border border-[#26262A] bg-[#0E0E10] px-1.5 py-0.5 font-mono text-[11px] text-[#EDEDED]">
            factory.lock
          </code>
          . Secret values are never exposed.
        </span>
      </div>

      {plugins.length === 0 ? (
        <div className="flex flex-col items-center justify-center rounded-xl border border-[#26262A] bg-[#131316] px-6 py-12 text-center">
          <div className="flex h-10 w-10 items-center justify-center rounded-xl border border-[#26262A] bg-[#0E0E10] text-[#71717A]">
            <Plug className="h-5 w-5" />
          </div>
          <h3 className="mt-3 text-sm font-semibold text-[#EDEDED]">
            No plugins registered
          </h3>
          <p className="mt-1 max-w-md text-xs text-[#71717A]">
            Declare built-in or external plugins in factory.yaml and pin them
            with factory.lock.
          </p>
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
                className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
              >
                <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[#26262A] pb-3">
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Plug className="h-4 w-4 text-[#A1A1AA]" />
                      <h3 className="font-mono text-sm font-semibold text-[#EDEDED]">
                        {plugin.name}
                      </h3>
                      <span
                        className={`rounded border px-2 py-0.5 font-mono text-[10px] uppercase tracking-wider ${
                          plugin.builtin
                            ? "border-[#26262A] bg-[#0E0E10] text-[#A1A1AA]"
                            : "border-[#38BDF8]/30 bg-[#38BDF8]/10 text-[#38BDF8]"
                        }`}
                      >
                        {plugin.builtin ? "built-in" : "external"}
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-3 font-mono text-[11px] tabular-nums text-[#71717A]">
                      {plugin.version && <span>v{plugin.version}</span>}
                      {plugin.api && <span>api: {plugin.api}</span>}
                      <span>{plugin.started ? "started" : "stopped"}</span>
                    </div>
                  </div>

                  <span
                    className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 font-mono text-[11px] font-medium ${
                      healthy
                        ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
                        : "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]"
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
                      healthy ? "text-[#A1A1AA]" : "text-[#F87171]"
                    }`}
                  >
                    {plugin.health.error || plugin.health.detail}
                  </p>
                )}

                <dl className="mt-4 space-y-3 text-xs">
                  <div>
                    <dt className="text-[11px] font-medium text-[#71717A]">
                      Capabilities (provides)
                    </dt>
                    <dd className="mt-1 flex flex-wrap gap-1.5">
                      {(plugin.provides ?? []).length > 0 ? (
                        plugin.provides.map((cap, idx) => (
                          <span
                            key={idx}
                            className="rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED]"
                          >
                            {cap.kind}
                            {cap.role ? `:${cap.role}` : ""}
                          </span>
                        ))
                      ) : (
                        <span className="text-[#52525B]">None</span>
                      )}
                    </dd>
                  </div>

                  <div>
                    <dt className="text-[11px] font-medium text-[#71717A]">
                      Hooks
                    </dt>
                    <dd className="mt-1 flex flex-wrap gap-1.5">
                      {(plugin.hooks ?? []).length > 0 ? (
                        plugin.hooks.map((hook) => (
                          <span
                            key={hook}
                            className="rounded border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#A1A1AA]"
                          >
                            {hook}
                          </span>
                        ))
                      ) : (
                        <span className="text-[#52525B]">None</span>
                      )}
                    </dd>
                  </div>

                  <div className="space-y-1.5 rounded-lg border border-[#26262A] bg-[#0E0E10] p-3">
                    <div className="font-medium text-[#EDEDED]">
                      Declared Permissions
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-[#71717A]">Network</span>
                      <span className="font-mono text-[#EDEDED]">
                        {network.length > 0 ? network.join(", ") : "none"}
                      </span>
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-[#71717A]">Secret Names</span>
                      <span className="font-mono text-[#FBBF24]">
                        {secrets.length > 0 ? secrets.join(", ") : "none"}
                      </span>
                    </div>
                    <div className="flex flex-wrap justify-between gap-2">
                      <span className="text-[#71717A]">Filesystem</span>
                      <span className="font-mono text-[#EDEDED]">
                        {filesystem}
                      </span>
                    </div>
                  </div>

                  {(plugin.source ||
                    plugin.manifest_sha256 ||
                    plugin.image_digest) && (
                    <div className="space-y-1 font-mono text-[11px] text-[#71717A]">
                      {plugin.source && (
                        <div className="truncate">source: {plugin.source}</div>
                      )}
                      {plugin.commit && <div>commit: {plugin.commit}</div>}
                      {plugin.image_digest && (
                        <div className="truncate">
                          digest: {plugin.image_digest}
                        </div>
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
