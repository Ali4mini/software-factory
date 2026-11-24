import { AlertTriangle, Hammer, Loader2 } from "lucide-react";
import { Principal, SandboxImageStatus } from "../api/client";

export interface SandboxImageBannerProps {
  status: SandboxImageStatus | null;
  principal: Principal | null;
  building: boolean;
  buildError: string | null;
  onBuildNow: () => void;
}

export function SandboxImageBanner({
  status,
  principal,
  building,
  buildError,
  onBuildNow,
}: SandboxImageBannerProps) {
  if (!status || status.ready) {
    return null;
  }

  const isOperator = principal?.role === "operator";
  const isBuilding = building || Boolean(status.building);
  const displayError = buildError || status.last_build_error || null;
  const title = status.configured
    ? "Sandbox image not built"
    : "Sandbox image not configured";

  const setupHint = status.configured && status.image
    ? `docker build -t ${status.image} .devcontainer`
    : "factory stamp --repo-dir <path-to-repo> --force";

  return (
    <div
      data-testid="sandbox-image-guard"
      role="alert"
      className="mb-4 rounded-xl border border-amber-500/40 bg-amber-500/10 p-4 text-amber-100"
    >
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex items-start gap-3">
          <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0 text-amber-400" />
          <div className="space-y-1">
            <h3 className="text-sm font-semibold text-amber-100">{title}</h3>
            <p className="text-xs text-amber-200/90">
              {status.reason ||
                "Runs cannot execute until the configured sandbox image is built locally."}
            </p>
            <p className="font-mono text-[11px] text-amber-200/80">
              Setup: <code>{setupHint}</code>
            </p>
            {displayError && (
              <pre
                data-testid="sandbox-build-error"
                className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 font-mono text-xs text-rose-200"
              >
                {displayError}
              </pre>
            )}
          </div>
        </div>

        {status.can_build && isOperator && (
          <button
            type="button"
            data-testid="sandbox-build-now-btn"
            disabled={isBuilding}
            onClick={onBuildNow}
            className="inline-flex items-center gap-2 rounded-lg bg-amber-500 px-3.5 py-2 text-xs font-semibold text-slate-950 hover:bg-amber-400 disabled:opacity-60"
          >
            {isBuilding ? (
              <>
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                <span>Building Sandbox...</span>
              </>
            ) : (
              <>
                <Hammer className="h-3.5 w-3.5" />
                <span>Build Now</span>
              </>
            )}
          </button>
        )}
      </div>
    </div>
  );
}
