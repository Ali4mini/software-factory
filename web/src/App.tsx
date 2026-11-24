import { FormEvent, useCallback, useEffect, useMemo, useState } from "react";
import {
  Activity,
  Bot,
  Cpu,
  History,
  KeyRound,
  LogOut,
  PauseCircle,
  PlayCircle,
  Plug,
  Radio,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  TerminalSquare,
  UserCheck,
  X,
} from "lucide-react";
import {
  APIError,
  CapacityResponse,
  FactoryEvent,
  Principal,
  Run,
  SandboxImageStatus,
  buildSandboxImage,
  fetchCapacity,
  fetchMe,
  fetchRuns,
  fetchSandboxStatus,
  getOperatorToken,
  logout,
  setOperatorToken,
} from "./api/client";
import { SandboxImageBanner } from "./components/SandboxImageBanner";
import { EventStreamStatus, useEventStream } from "./hooks/useEventStream";
import { CapacityPage } from "./pages/CapacityPage";
import { CrewConfigPage } from "./pages/CrewConfigPage";
import { PluginsPage } from "./pages/PluginsPage";
import { RetroPage } from "./pages/RetroPage";
import { RunDetailPage } from "./pages/RunDetailPage";
import { RunsPage } from "./pages/RunsPage";

export type NavSection =
  | "runs"
  | "crew-config"
  | "plugins"
  | "retro"
  | "capacity";

interface NavItem {
  id: NavSection;
  label: string;
  subtitle: string;
  icon: typeof Activity;
}

const NAV_ITEMS: NavItem[] = [
  {
    id: "runs",
    label: "Runs",
    subtitle: "Live queue & history",
    icon: Activity,
  },
  {
    id: "crew-config",
    label: "Crew & Config",
    subtitle: "Edit factory.yaml",
    icon: Bot,
  },
  {
    id: "plugins",
    label: "Plugins",
    subtitle: "Manifests & health",
    icon: Plug,
  },
  {
    id: "retro",
    label: "Retro",
    subtitle: "Patterns & weekly PR cap",
    icon: History,
  },
  {
    id: "capacity",
    label: "Queue & Capacity",
    subtitle: "Knobs & preemption",
    icon: Cpu,
  },
];

type QueueBadgeState = "running" | "paused" | "preempted" | "unknown";

function deriveQueueState(capacity: CapacityResponse | null): QueueBadgeState {
  if (!capacity) {
    return "unknown";
  }
  if (capacity.preemption?.preempted) {
    return "preempted";
  }
  if (capacity.queue_paused) {
    return "paused";
  }
  return "running";
}

function queueBadgeStyle(state: QueueBadgeState): {
  label: string;
  classes: string;
  Icon: typeof PlayCircle;
} {
  switch (state) {
    case "paused":
      return {
        label: "Paused",
        classes: "border-amber-500/40 bg-amber-500/10 text-amber-300",
        Icon: PauseCircle,
      };
    case "preempted":
      return {
        label: "Preempted",
        classes: "border-rose-500/40 bg-rose-500/10 text-rose-300",
        Icon: ShieldAlert,
      };
    case "running":
      return {
        label: "Running",
        classes: "border-emerald-500/40 bg-emerald-500/10 text-emerald-300",
        Icon: PlayCircle,
      };
    default:
      return {
        label: "Syncing",
        classes: "border-slate-700 bg-slate-800/70 text-slate-300",
        Icon: RefreshCw,
      };
  }
}

function ssePillStyle(status: EventStreamStatus): {
  label: string;
  dot: string;
  classes: string;
} {
  switch (status) {
    case "connected":
      return {
        label: "SSE Live",
        dot: "bg-emerald-400",
        classes: "border-emerald-500/30 bg-emerald-500/10 text-emerald-300",
      };
    case "reconnecting":
      return {
        label: "Reconnecting",
        dot: "bg-amber-400 animate-pulse",
        classes: "border-amber-500/30 bg-amber-500/10 text-amber-300",
      };
    case "connecting":
      return {
        label: "Connecting",
        dot: "bg-cyan-400 animate-pulse",
        classes: "border-cyan-500/30 bg-cyan-500/10 text-cyan-300",
      };
    default:
      return {
        label: "Disconnected",
        dot: "bg-slate-500",
        classes: "border-slate-700 bg-slate-900 text-slate-400",
      };
  }
}

export function App() {
  const [activeSection, setActiveSection] = useState<NavSection>("runs");
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null);
  const [runsRefreshTick, setRunsRefreshTick] = useState(0);
  const [principal, setPrincipal] = useState<Principal | null>(null);
  const [authRequired, setAuthRequired] = useState(false);
  const [authModalOpen, setAuthModalOpen] = useState(false);
  const [tokenInput, setTokenInput] = useState("");
  const [authError, setAuthError] = useState<string | null>(null);
  const [authSubmitting, setAuthSubmitting] = useState(false);

  const [capacity, setCapacity] = useState<CapacityResponse | null>(null);
  const [runs, setRuns] = useState<Run[]>([]);
  const [sandboxStatus, setSandboxStatus] = useState<SandboxImageStatus | null>(null);
  const [sandboxBuilding, setSandboxBuilding] = useState(false);
  const [sandboxBuildError, setSandboxBuildError] = useState<string | null>(null);
  const [snapshotError, setSnapshotError] = useState<string | null>(null);

  const refreshSnapshot = useCallback(async () => {
    try {
      const [meRes, capRes, runsRes, sbRes] = await Promise.allSettled([
        fetchMe(),
        fetchCapacity(),
        fetchRuns({ limit: 50 }),
        fetchSandboxStatus(),
      ]);

      if (meRes.status === "fulfilled") {
        setPrincipal(meRes.value);
        setAuthRequired(false);
        setAuthModalOpen(false);
      } else if (
        meRes.reason instanceof APIError &&
        meRes.reason.status === 401
      ) {
        setPrincipal(null);
        setAuthRequired(true);
        setAuthModalOpen(true);
      }

      if (capRes.status === "fulfilled") {
        setCapacity(capRes.value);
      }
      if (sbRes.status === "fulfilled") {
        setSandboxStatus(sbRes.value);
      }
      if (runsRes.status === "fulfilled") {
        setRuns(runsRes.value.runs);
        setSnapshotError(null);
      } else if (
        runsRes.reason instanceof APIError &&
        runsRes.reason.status !== 401
      ) {
        setSnapshotError(runsRes.reason.message);
      }
    } catch (err) {
      setSnapshotError(
        err instanceof Error ? err.message : "Failed to load control-plane state"
      );
    }
  }, []);

  const handleBuildSandbox = useCallback(async () => {
    setSandboxBuilding(true);
    setSandboxBuildError(null);
    try {
      const updated = await buildSandboxImage();
      setSandboxStatus(updated);
      if (!updated.building) {
        setSandboxBuilding(false);
      }
    } catch (err) {
      setSandboxBuilding(false);
      setSandboxBuildError(
        err instanceof APIError
          ? err.message
          : err instanceof Error
            ? err.message
            : "Failed to build sandbox image"
      );
    }
  }, []);

  useEffect(() => {
    if (!sandboxStatus?.building) {
      return;
    }
    let cancelled = false;
    const timer = window.setInterval(() => {
      void fetchSandboxStatus()
        .then((next) => {
          if (cancelled) {
            return;
          }
          setSandboxStatus(next);
          if (!next.building) {
            setSandboxBuilding(false);
          }
        })
        .catch(() => {
          // Keep polling until the build finishes or user resyncs.
        });
    }, 1500);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [sandboxStatus?.building]);

  useEffect(() => {
    void refreshSnapshot();
  }, [refreshSnapshot]);

  const handleStreamEvent = useCallback(
    (ev: FactoryEvent) => {
      if (
        ev.event_type === "queue_paused" ||
        ev.event_type === "queue_resumed" ||
        ev.event_type === "knob_updated" ||
        ev.event_type === "config_updated" ||
        ev.event_type.startsWith("run_") ||
        ev.event_type.startsWith("step_") ||
        ev.event_type === "human_answered"
      ) {
        setRunsRefreshTick((n) => n + 1);
        void refreshSnapshot();
      }
    },
    [refreshSnapshot]
  );

  const handleStreamUnauthorized = useCallback(() => {
    setPrincipal(null);
    setAuthRequired(true);
    setAuthModalOpen(true);
  }, []);

  const stream = useEventStream({
    enabled: !authRequired,
    onEvent: handleStreamEvent,
    onResync: refreshSnapshot,
    onUnauthorized: handleStreamUnauthorized,
  });

  const handleTokenSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const candidate = tokenInput.trim();
    if (!candidate) {
      setAuthError("Enter an operator bearer token.");
      return;
    }

    setAuthSubmitting(true);
    setAuthError(null);
    setOperatorToken(candidate);
    try {
      const me = await fetchMe();
      setPrincipal(me);
      setAuthRequired(false);
      setAuthModalOpen(false);
      setTokenInput("");
      await refreshSnapshot();
    } catch (err) {
      setOperatorToken(null);
      setAuthError(
        err instanceof APIError
          ? err.message
          : "Unable to verify operator token"
      );
    } finally {
      setAuthSubmitting(false);
    }
  };

  const handleSignOut = async () => {
    setOperatorToken(null);
    try {
      await logout();
    } catch {
      // Logout endpoint is only registered when GitHub OAuth is enabled.
    }
    setPrincipal(null);
    setAuthRequired(true);
    setAuthModalOpen(true);
  };

  const projectName = capacity?.project?.trim() || "Project Factory";
  const queueState = deriveQueueState(capacity);
  const queueBadge = queueBadgeStyle(queueState);
  const ssePill = ssePillStyle(stream.status);
  const activeNav = useMemo(
    () => NAV_ITEMS.find((item) => item.id === activeSection) ?? NAV_ITEMS[0],
    [activeSection]
  );

  const QueueIcon = queueBadge.Icon;
  const hasStoredToken = Boolean(getOperatorToken());

  return (
    <div className="flex min-h-screen bg-slate-950 text-slate-100">
      {/* Sidebar Navigation */}
      <aside className="flex w-64 shrink-0 flex-col border-r border-slate-800/80 bg-slate-900/70">
        <div className="flex items-center gap-3 border-b border-slate-800/80 px-5 py-4">
          <div className="flex h-9 w-9 items-center justify-center rounded-lg border border-cyan-500/30 bg-cyan-500/10 text-cyan-300">
            <TerminalSquare className="h-5 w-5" />
          </div>
          <div className="min-w-0">
            <p className="truncate text-sm font-semibold tracking-tight text-slate-100">
              Software Factory
            </p>
            <p className="truncate font-mono text-[11px] uppercase tracking-wider text-slate-400">
              Control Plane
            </p>
          </div>
        </div>

        <nav
          aria-label="Control plane sections"
          className="flex-1 space-y-1 px-3 py-4"
        >
          {NAV_ITEMS.map((item) => {
            const Icon = item.icon;
            const active = item.id === activeSection;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => {
                  setActiveSection(item.id);
                  setSelectedRunId(null);
                }}
                aria-current={active ? "page" : undefined}
                className={`flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left transition-colors ${
                  active
                    ? "border border-cyan-500/30 bg-cyan-500/10 text-cyan-100 shadow-sm"
                    : "border border-transparent text-slate-300 hover:bg-slate-800/60 hover:text-slate-100"
                }`}
              >
                <Icon
                  className={`h-4 w-4 shrink-0 ${
                    active ? "text-cyan-300" : "text-slate-400"
                  }`}
                />
                <div className="min-w-0">
                  <div className="truncate text-sm font-medium">{item.label}</div>
                  <div className="truncate text-xs text-slate-400">
                    {item.subtitle}
                  </div>
                </div>
              </button>
            );
          })}
        </nav>

        <div className="border-t border-slate-800/80 px-4 py-3 text-xs text-slate-400">
          <div className="flex items-center gap-2 text-slate-300">
            <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
            <span>Per-project isolated console</span>
          </div>
          <p className="mt-1 text-[11px] leading-relaxed text-slate-500">
            factory.yaml is live-editable in Crew &amp; Config, except risk_policy (host-only).
          </p>
        </div>
      </aside>

      {/* Main Column */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Top Operational Header */}
        <header className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800/80 bg-slate-900/40 px-6 py-3.5 backdrop-blur">
          <div className="flex min-w-0 items-center gap-3">
            <span className="rounded-md border border-slate-700/80 bg-slate-900 px-2.5 py-1 font-mono text-xs font-medium text-slate-200">
              {projectName}
            </span>
            <h1 className="truncate text-sm font-semibold text-slate-200">
              {activeNav.label}
            </h1>
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            {/* Live SSE Connection Pill */}
            <div
              data-testid="sse-status-pill"
              className={`inline-flex items-center gap-2 rounded-full border px-3 py-1 text-xs font-medium ${ssePill.classes}`}
              title={
                stream.lastEventId !== null
                  ? `Last Event ID: ${stream.lastEventId}`
                  : "Awaiting SSE events"
              }
            >
              <span className={`h-2 w-2 rounded-full ${ssePill.dot}`} />
              <Radio className="h-3.5 w-3.5" />
              <span>{ssePill.label}</span>
              {stream.lastEventId !== null && (
                <span className="font-mono text-[11px] opacity-80">
                  #{stream.lastEventId}
                </span>
              )}
            </div>

            {/* Live Queue Status Badge */}
            <div
              data-testid="queue-status-badge"
              className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium ${queueBadge.classes}`}
            >
              <QueueIcon className="h-3.5 w-3.5" />
              <span>Queue: {queueBadge.label}</span>
            </div>

            {/* Authenticated Operator Indicator */}
            {principal ? (
              <div
                data-testid="operator-identity"
                className="inline-flex items-center gap-2 rounded-full border border-slate-700 bg-slate-900 px-3 py-1 text-xs text-slate-200"
              >
                <UserCheck className="h-3.5 w-3.5 text-cyan-400" />
                <span className="font-mono font-medium">{principal.actor_id}</span>
                <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wider text-cyan-300">
                  {principal.role}
                </span>
                <button
                  type="button"
                  onClick={() => void handleSignOut()}
                  className="ml-1 rounded p-0.5 text-slate-400 hover:bg-slate-800 hover:text-slate-100"
                  title="Sign out"
                  aria-label="Sign out"
                >
                  <LogOut className="h-3.5 w-3.5" />
                </button>
              </div>
            ) : (
              <button
                type="button"
                onClick={() => setAuthModalOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-full border border-amber-500/40 bg-amber-500/10 px-3 py-1 text-xs font-medium text-amber-200 hover:bg-amber-500/20"
              >
                <KeyRound className="h-3.5 w-3.5" />
                <span>Sign in</span>
              </button>
            )}
          </div>
        </header>

        {/* Main View Slot */}
        <main className="flex-1 overflow-y-auto p-6">
          <SandboxImageBanner
            status={sandboxStatus}
            principal={principal}
            building={sandboxBuilding}
            buildError={sandboxBuildError}
            onBuildNow={() => void handleBuildSandbox()}
          />

          {snapshotError && (
            <div className="mb-4 rounded-lg border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-sm text-rose-200">
              {snapshotError}
            </div>
          )}

          <section
            aria-label={activeNav.label}
            className="space-y-6 rounded-xl border border-slate-800/90 bg-slate-900/50 p-6"
          >
            <div className="flex flex-wrap items-start justify-between gap-4 border-b border-slate-800/80 pb-4">
              <div>
                <h2 className="text-lg font-semibold text-slate-100">
                  {activeNav.label}
                </h2>
                <p className="mt-1 text-sm text-slate-400">
                  {activeNav.subtitle}
                </p>
              </div>
              <button
                type="button"
                onClick={() => {
                  setRunsRefreshTick((n) => n + 1);
                  void refreshSnapshot();
                }}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/70 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
              >
                <RefreshCw className="h-3.5 w-3.5" />
                <span>Resync Snapshot</span>
              </button>
            </div>

            {activeSection === "runs" &&
              (selectedRunId ? (
                <RunDetailPage
                  runId={selectedRunId}
                  principal={principal}
                  onBack={() => setSelectedRunId(null)}
                  onRunUpdated={() => {
                    setRunsRefreshTick((n) => n + 1);
                    void refreshSnapshot();
                  }}
                />
              ) : (
                <RunsPage
                  runs={runs}
                  onSelectRun={(runId) => setSelectedRunId(runId)}
                  refreshTrigger={runsRefreshTick}
                />
              ))}

            {activeSection === "crew-config" && (
              <CrewConfigPage principal={principal} />
            )}

            {activeSection === "plugins" && <PluginsPage />}

            {activeSection === "retro" && <RetroPage principal={principal} />}

            {activeSection === "capacity" && (
              <CapacityPage
                principal={principal}
                refreshTrigger={runsRefreshTick}
                onCapacityChanged={() => void refreshSnapshot()}
              />
            )}
          </section>
        </main>
      </div>

      {/* Operator Authentication Modal (Bearer Token or GitHub OAuth) */}
      {authModalOpen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="operator-auth-title"
          className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4 backdrop-blur-sm"
        >
          <div className="w-full max-w-md rounded-xl border border-slate-800 bg-slate-900 p-6 shadow-2xl">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h2
                  id="operator-auth-title"
                  className="text-base font-semibold text-slate-100"
                >
                  Operator Authentication
                </h2>
                <p className="mt-1 text-xs text-slate-400">
                  Authenticate over the private VPN with your operator bearer
                  token or GitHub OAuth session.
                </p>
              </div>
              {!authRequired && (
                <button
                  type="button"
                  onClick={() => setAuthModalOpen(false)}
                  className="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-100"
                  aria-label="Close sign-in dialog"
                >
                  <X className="h-4 w-4" />
                </button>
              )}
            </div>

            {authError && (
              <div className="mt-4 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
                {authError}
              </div>
            )}

            <form onSubmit={(e) => void handleTokenSubmit(e)} className="mt-4 space-y-3">
              <div>
                <label
                  htmlFor="operator-token-input"
                  className="block text-xs font-medium text-slate-300"
                >
                  Operator Bearer Token
                </label>
                <input
                  id="operator-token-input"
                  type="password"
                  value={tokenInput}
                  onChange={(e) => setTokenInput(e.target.value)}
                  placeholder={
                    hasStoredToken ? "Token saved in browser" : "Paste operator token"
                  }
                  autoComplete="current-password"
                  className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-sm text-slate-100 placeholder:text-slate-500 focus:border-cyan-500 focus:outline-none"
                />
              </div>

              <button
                type="submit"
                disabled={authSubmitting}
                className="w-full rounded-lg bg-cyan-600 px-4 py-2 text-sm font-medium text-white hover:bg-cyan-500 disabled:opacity-50"
              >
                {authSubmitting ? "Verifying token..." : "Sign in with Token"}
              </button>
            </form>

            <div className="my-4 flex items-center gap-3 text-xs text-slate-500">
              <div className="h-px flex-1 bg-slate-800" />
              <span>or</span>
              <div className="h-px flex-1 bg-slate-800" />
            </div>

            <a
              href="/api/v1/auth/github/login"
              className="flex w-full items-center justify-center gap-2 rounded-lg border border-slate-700 bg-slate-800/80 px-4 py-2 text-sm font-medium text-slate-100 hover:bg-slate-800"
            >
              Sign in with GitHub OAuth
            </a>
          </div>
        </div>
      )}
    </div>
  );
}

export default App;
