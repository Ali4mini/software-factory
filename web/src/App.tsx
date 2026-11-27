import { FormEvent, useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  ArrowRight,
  Bot,
  ChevronDown,
  Cpu,
  Fingerprint,
  History,
  KeyRound,
  LogOut,
  Menu,
  MessageSquare,
  MessageSquareWarning,
  PauseCircle,
  PlayCircle,
  Plug,
  Plus,
  Radio,
  RefreshCw,
  Search,
  Settings,
  ShieldAlert,
  TerminalSquare,
  UserCheck,
  X,
} from "lucide-react";
import {
  APIError,
  CapacityResponse,
  GitHubCheckResult,
  LabelsCheckResult,
  createMissingLabels,
  fetchGitHubCheck,
  fetchLabelsCheck,
  ConfigResponse,
  FactoryEvent,
  HealthResponse,
  Principal,
  Run,
  SandboxImageStatus,
  SubmitResponse,
  WebAuthnStatusResponse,
  beginWebAuthnLogin,
  buildSandboxImage,
  fetchCapacity,
  fetchConfig,
  fetchHealth,
  fetchMe,
  fetchRuns,
  fetchSandboxStatus,
  fetchWebAuthnStatus,
  finishWebAuthnLogin,
  getOperatorToken,
  logout,
  SubscriptionUsage,
  fetchSubscriptionUsage,
  pauseQueue,
  resumeQueue,
  setOperatorToken,
} from "./api/client";
import {
  formatWebAuthnError,
  isWebAuthnSupported,
  prepareRequestOptions,
  serializeAssertionCredential,
} from "./utils/webauthn";
import {
  CommandPalette,
  PaletteSectionId,
} from "./components/CommandPalette";
import { ChatDrawer } from "./components/ChatDrawer";
import { SandboxImageBanner } from "./components/SandboxImageBanner";
import { SubmitTaskModal } from "./components/SubmitTaskModal";
import { EventStreamStatus, useEventStream } from "./hooks/useEventStream";
import { CapacityPage } from "./pages/CapacityPage";
import { CrewConfigPage } from "./pages/CrewConfigPage";
import { PluginsPage } from "./pages/PluginsPage";
import { RetroPage } from "./pages/RetroPage";
import { RunDetailPage } from "./pages/RunDetailPage";
import { RunsPage } from "./pages/RunsPage";
import { formatCostOrSubscription } from "./utils/format";

export type NavSection = PaletteSectionId;

interface NavItem {
  id: NavSection;
  label: string;
  ariaLabel?: string;
  title: string;
  subtitle: string;
  icon: typeof Activity;
}

const NAV_ITEMS: NavItem[] = [
  {
    id: "runs",
    label: "Runs",
    title: "Runs",
    subtitle: "Pipeline queue, live status & execution telemetry",
    icon: Activity,
  },
  {
    id: "crew-config",
    label: "Crew",
    ariaLabel: "Crew & Config",
    title: "Crew & Runtime Knobs",
    subtitle: "Agent harnesses, model escalation tiers & live admission knobs",
    icon: Bot,
  },
  {
    id: "plugins",
    label: "Plugins",
    title: "Plugins",
    subtitle: "Installed manifests, capability permissions & health checks",
    icon: Plug,
  },
  {
    id: "retro",
    label: "Retro",
    title: "Retrospective",
    subtitle: "Recurring failure clusters, trend lines & weekly PR cap",
    icon: History,
  },
  {
    id: "capacity",
    label: "Capacity",
    ariaLabel: "Queue & Capacity",
    title: "Capacity & Spend",
    subtitle: "Host load, sandbox slots, queue depth & 30-day metrics",
    icon: Cpu,
  },
  {
    id: "settings",
    label: "Settings",
    ariaLabel: "Settings",
    title: "Project & Policy Settings",
    subtitle: "Repository config, verify commands, sandbox limits & host-only risk policy",
    icon: Settings,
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
        classes: "border-[#FBBF24]/35 bg-[#FBBF24]/10 text-[#FBBF24]",
        Icon: PauseCircle,
      };
    case "preempted":
      return {
        label: "Preempted",
        classes: "border-[#F87171]/35 bg-[#F87171]/10 text-[#F87171]",
        Icon: ShieldAlert,
      };
    case "running":
      return {
        label: "Running",
        classes: "border-[#34D399]/35 bg-[#34D399]/10 text-[#34D399]",
        Icon: PlayCircle,
      };
    default:
      return {
        label: "Syncing",
        classes: "border-[#26262A] bg-[#131316] text-[#A1A1AA]",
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
        dot: "bg-[#34D399]",
        classes: "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]",
      };
    case "reconnecting":
      return {
        label: "Reconnecting",
        dot: "animate-pulse bg-[#FBBF24]",
        classes: "border-[#FBBF24]/30 bg-[#FBBF24]/10 text-[#FBBF24]",
      };
    case "connecting":
      return {
        label: "Connecting",
        dot: "animate-pulse bg-[#38BDF8]",
        classes: "border-[#38BDF8]/30 bg-[#38BDF8]/10 text-[#38BDF8]",
      };
    default:
      return {
        label: "Disconnected",
        dot: "bg-[#71717A]",
        classes: "border-[#26262A] bg-[#131316] text-[#71717A]",
      };
  }
}

interface SignInCardProps {
  title?: string;
  subtitle?: string;
  authError: string | null;
  tokenInput: string;
  hasStoredToken: boolean;
  submitting: boolean;
  showWebAuthnButton: boolean;
  webauthnSubmitting: boolean;
  canClose: boolean;
  onTokenChange: (next: string) => void;
  onSubmit: (e: FormEvent) => void;
  onWebAuthnSignIn: () => void;
  onClose?: () => void;
}

function SignInCard({
  title = "Software Factory",
  subtitle = "Sign in to access the per-project control plane with your passkey, operator token, or GitHub OAuth session.",
  authError,
  tokenInput,
  hasStoredToken,
  submitting,
  showWebAuthnButton,
  webauthnSubmitting,
  canClose,
  onTokenChange,
  onSubmit,
  onWebAuthnSignIn,
  onClose,
}: SignInCardProps) {
  const busy = submitting || webauthnSubmitting;
  return (
    <div className="w-full max-w-md rounded-xl border border-[#26262A] bg-[#131316] p-6">
      <div className="flex items-start justify-between gap-3">
        <div className="flex items-center gap-3">
          <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-[#26262A] bg-[#0E0E10] text-[#B4F224]">
            <TerminalSquare className="h-4 w-4" />
          </div>
          <div>
            <h2
              id="operator-auth-title"
              className="text-base font-semibold tracking-tight text-[#EDEDED]"
            >
              {title}
            </h2>
            <p className="font-mono text-[11px] text-[#71717A]">
              Control Plane Authentication
            </p>
          </div>
        </div>
        {canClose && onClose && (
          <button
            type="button"
            onClick={onClose}
            className="rounded-md p-1 text-[#71717A] transition-colors hover:bg-[#18181B] hover:text-[#EDEDED]"
            aria-label="Close sign-in dialog"
          >
            <X className="h-4 w-4" />
          </button>
        )}
      </div>

      <p className="mt-4 text-xs leading-relaxed text-[#A1A1AA]">{subtitle}</p>

      {authError && (
        <div
          role="alert"
          className="mt-4 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]"
        >
          {authError}
        </div>
      )}

      {showWebAuthnButton && (
        <>
          <button
            type="button"
            disabled={busy}
            onClick={onWebAuthnSignIn}
            className="mt-4 flex w-full items-center justify-center gap-2 rounded-lg bg-[#B4F224] px-4 py-2 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Fingerprint className="h-4 w-4" />
            <span>
              {webauthnSubmitting
                ? "Verifying passkey..."
                : "Sign in with Passkey / Security Key"}
            </span>
          </button>

          <div className="my-4 flex items-center gap-3 text-[11px] text-[#52525B]">
            <div className="h-px flex-1 bg-[#26262A]" />
            <span className="font-mono uppercase">or</span>
            <div className="h-px flex-1 bg-[#26262A]" />
          </div>
        </>
      )}

      <form onSubmit={onSubmit} className={`${showWebAuthnButton ? "" : "mt-4 "}space-y-3.5`}>
        <div>
          <label
            htmlFor="operator-token-input"
            className="block text-xs font-medium text-[#A1A1AA]"
          >
            Operator Bearer Token
          </label>
          <input
            id="operator-token-input"
            type="password"
            value={tokenInput}
            onChange={(e) => onTokenChange(e.target.value)}
            placeholder={
              hasStoredToken
                ? "Token saved in browser — paste new to replace"
                : "Paste operator token"
            }
            autoComplete="current-password"
            className="mt-1.5 w-full rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2 font-mono text-sm text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none"
          />
        </div>

        <button
          type="submit"
          disabled={busy}
          className={`w-full rounded-lg px-4 py-2 text-xs font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${
            showWebAuthnButton
              ? "border border-[#26262A] bg-[#0E0E10] text-[#EDEDED] hover:border-[#3F3F46] hover:bg-[#18181B]"
              : "bg-[#B4F224] text-[#0A0A0B] hover:bg-[#c6fa47]"
          }`}
        >
          {submitting ? "Verifying token..." : "Sign in with Token"}
        </button>
      </form>

      <div className="my-4 flex items-center gap-3 text-[11px] text-[#52525B]">
        <div className="h-px flex-1 bg-[#26262A]" />
        <span className="font-mono uppercase">or</span>
        <div className="h-px flex-1 bg-[#26262A]" />
      </div>

      <a
        href="/api/v1/auth/github/login"
        className="flex w-full items-center justify-center gap-2 rounded-lg border border-[#26262A] bg-[#0E0E10] px-4 py-2 text-xs font-medium text-[#EDEDED] transition-colors hover:border-[#3F3F46] hover:bg-[#18181B]"
      >
        <KeyRound className="h-3.5 w-3.5 text-[#A1A1AA]" />
        <span>Sign in with GitHub OAuth</span>
      </a>
    </div>
  );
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
  const [webauthnStatus, setWebauthnStatus] =
    useState<WebAuthnStatusResponse | null>(null);
  const [webauthnSubmitting, setWebauthnSubmitting] = useState(false);

  const [capacity, setCapacity] = useState<CapacityResponse | null>(null);
  const [configData, setConfigData] = useState<ConfigResponse | null>(null);
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [runs, setRuns] = useState<Run[]>([]);
  const [subscriptions, setSubscriptions] = useState<SubscriptionUsage[]>([]);
  const [sandboxStatus, setSandboxStatus] = useState<SandboxImageStatus | null>(null);
  const [ghCheck, setGhCheck] = useState<GitHubCheckResult | null>(null);
  const [labelsCheck, setLabelsCheck] = useState<LabelsCheckResult | null>(null);
  const [creatingLabels, setCreatingLabels] = useState(false);

  useEffect(() => {
    fetchGitHubCheck().then(setGhCheck).catch(() => {});
    fetchLabelsCheck().then(setLabelsCheck).catch(() => {});
  }, []);

  const handleCreateLabels = async () => {
    setCreatingLabels(true);
    try {
      const updated = await createMissingLabels();
      setLabelsCheck(updated);
    } catch {
      // ignore
    } finally {
      setCreatingLabels(false);
    }
  };
  const [sandboxBuilding, setSandboxBuilding] = useState(false);
  const [sandboxBuildError, setSandboxBuildError] = useState<string | null>(null);
  const [snapshotError, setSnapshotError] = useState<string | null>(null);

  const [paletteOpen, setPaletteOpen] = useState(false);
  const [chatOpen, setChatOpen] = useState(false);
  const [submitModalOpen, setSubmitModalOpen] = useState(false);
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [operatorMenuOpen, setOperatorMenuOpen] = useState(false);
  const [queueBusy, setQueueBusy] = useState(false);
  const [queueActionError, setQueueActionError] = useState<string | null>(null);

  const operatorMenuRef = useRef<HTMLDivElement | null>(null);

  const refreshSnapshot = useCallback(async () => {
    try {
      const [meRes, capRes, runsRes, cfgRes, healthRes, sbRes, subRes] =
        await Promise.allSettled([
          fetchMe(),
          fetchCapacity(),
          fetchRuns({ limit: 100 }),
          fetchConfig(),
          fetchHealth(),
          fetchSandboxStatus(),
          fetchSubscriptionUsage(),
        ]);

      let sawUnauthorized = false;

      if (meRes.status === "fulfilled") {
        setPrincipal(meRes.value);
        setAuthRequired(false);
        setAuthModalOpen(false);
      } else if (
        meRes.reason instanceof APIError &&
        meRes.reason.status === 401
      ) {
        sawUnauthorized = true;
        setPrincipal(null);
        setAuthRequired(true);
      }

      if (capRes.status === "fulfilled") {
        setCapacity(capRes.value);
      } else if (
        capRes.reason instanceof APIError &&
        capRes.reason.status === 401
      ) {
        sawUnauthorized = true;
      }
      if (sbRes.status === "fulfilled") {
        setSandboxStatus(sbRes.value);
      }
      if (subRes.status === "fulfilled") {
        setSubscriptions(subRes.value.subscriptions ?? []);
      }

      if (runsRes.status === "fulfilled") {
        setRuns(runsRes.value.runs ?? []);
        setSnapshotError(null);
      } else if (
        runsRes.reason instanceof APIError &&
        runsRes.reason.status === 401
      ) {
        sawUnauthorized = true;
      } else if (runsRes.reason instanceof APIError) {
        setSnapshotError(runsRes.reason.message);
      }

      if (sawUnauthorized) {
        setAuthRequired(true);
      }

      if (cfgRes.status === "fulfilled") {
        setConfigData(cfgRes.value);
      }
      if (healthRes.status === "fulfilled") {
        setHealth(healthRes.value);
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

  useEffect(() => {
    if (!authRequired && !authModalOpen) {
      return;
    }
    let cancelled = false;
    void fetchWebAuthnStatus()
      .then((next) => {
        if (!cancelled) {
          setWebauthnStatus(next);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setWebauthnStatus(null);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [authRequired, authModalOpen]);

  // Support #/runs/{id} hash navigation (e.g. from assistant citation links)
  useEffect(() => {
    const syncHash = () => {
      const match = /^#\/runs\/([^/?#]+)/.exec(window.location.hash);
      if (match) {
        setActiveSection("runs");
        setSelectedRunId(decodeURIComponent(match[1]));
      }
    };
    syncHash();
    window.addEventListener("hashchange", syncHash);
    return () => window.removeEventListener("hashchange", syncHash);
  }, []);

  // Global Cmd+K / Ctrl+K shortcut for Command Palette
  useEffect(() => {
    const handleGlobalKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        if (authRequired) return;
        e.preventDefault();
        setPaletteOpen((prev) => !prev);
      } else if (e.key === "Escape") {
        setOperatorMenuOpen(false);
        setMobileNavOpen(false);
      }
    };
    window.addEventListener("keydown", handleGlobalKeyDown);
    return () => window.removeEventListener("keydown", handleGlobalKeyDown);
  }, [authRequired]);

  // Close operator popover on outside pointer interaction
  useEffect(() => {
    if (!operatorMenuOpen) return;
    const handleOutside = (e: MouseEvent) => {
      if (
        operatorMenuRef.current &&
        !operatorMenuRef.current.contains(e.target as Node)
      ) {
        setOperatorMenuOpen(false);
      }
    };
    document.addEventListener("mousedown", handleOutside);
    return () => document.removeEventListener("mousedown", handleOutside);
  }, [operatorMenuOpen]);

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
    setAuthModalOpen(false);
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

  const handleWebAuthnSignIn = async () => {
    if (webauthnSubmitting) {
      return;
    }
    setWebauthnSubmitting(true);
    setAuthError(null);
    try {
      const beginRes = await beginWebAuthnLogin();
      const requestOptions = prepareRequestOptions(beginRes.options);
      const cred = await navigator.credentials.get(requestOptions);
      if (!cred) {
        throw new Error("No passkey credential was returned by the browser.");
      }
      const serialized = serializeAssertionCredential(
        cred as PublicKeyCredential
      );
      const finishRes = await finishWebAuthnLogin({
        challenge_id: beginRes.challenge_id,
        credential: serialized,
      });
      setOperatorToken(null);
      setPrincipal(finishRes.principal);
      setAuthRequired(false);
      setAuthModalOpen(false);
      setTokenInput("");
      await refreshSnapshot();
    } catch (err) {
      setAuthError(
        err instanceof APIError ? err.message : formatWebAuthnError(err)
      );
    } finally {
      setWebauthnSubmitting(false);
    }
  };

  const handleSignOut = async () => {
    setOperatorMenuOpen(false);
    setOperatorToken(null);
    try {
      await logout();
    } catch {
      // Ignore logout errors while clearing local session state.
    }
    setPrincipal(null);
    setAuthRequired(true);
    setAuthModalOpen(false);
  };

  const isOperator =
    principal === null ||
    principal.role === "operator" ||
    principal.role === "admin";

  const handleToggleQueue = useCallback(async () => {
    if (!capacity || queueBusy || !isOperator) {
      return;
    }
    setQueueBusy(true);
    setQueueActionError(null);
    try {
      if (capacity.queue_paused) {
        await resumeQueue();
      } else {
        await pauseQueue();
      }
      await refreshSnapshot();
    } catch (err) {
      setQueueActionError(
        err instanceof APIError ? err.message : "Failed to toggle queue state"
      );
    } finally {
      setQueueBusy(false);
    }
  }, [capacity, queueBusy, isOperator, refreshSnapshot]);

  const waitingHumanRuns = useMemo(
    () => runs.filter((r) => r.status === "waiting_human"),
    [runs]
  );

  const weeklySpendUSD = useMemo(() => {
    const weekAgoMs = Date.now() - 7 * 24 * 60 * 60 * 1000;
    let total = 0;
    for (const run of runs) {
      const createdMs = Date.parse(run.created_at);
      if (!Number.isNaN(createdMs) && createdMs >= weekAgoMs) {
        total += run.estimated_cost_usd ?? 0;
      }
    }
    return total;
  }, [runs]);

  const projectName =
    configData?.config?.project?.name?.trim() ||
    capacity?.project?.trim() ||
    "Software Factory";
  const projectRepo =
    configData?.config?.project?.repo?.trim() ||
    (capacity?.project?.trim()
      ? `${capacity.project.trim()} · control-plane`
      : "control-plane");

  const queueState = deriveQueueState(capacity);
  const queueBadge = queueBadgeStyle(queueState);
  const ssePill = ssePillStyle(stream.status);
  const activeNav = useMemo(
    () => NAV_ITEMS.find((item) => item.id === activeSection) ?? NAV_ITEMS[0],
    [activeSection]
  );

  const QueueIcon = queueBadge.Icon;
  const hasStoredToken = Boolean(getOperatorToken());
  const showWebAuthnButton = Boolean(
    webauthnStatus?.enabled &&
      webauthnStatus?.has_credentials &&
      isWebAuthnSupported()
  );

  const handleSelectNav = (section: NavSection) => {
    setActiveSection(section);
    setSelectedRunId(null);
    setMobileNavOpen(false);
  };

  const handleSelectRun = (runId: string) => {
    setActiveSection("runs");
    setSelectedRunId(runId);
    setMobileNavOpen(false);
  };

  const handleTaskSubmitted = (res: SubmitResponse) => {
    setRunsRefreshTick((n) => n + 1);
    void refreshSnapshot();
    setActiveSection("runs");
    setSelectedRunId(res.run_id);
  };

  const factoryHealthInfo = useMemo(() => {
    if (health) {
      return health.ok
        ? {
            dot: "bg-[#34D399]",
            label: "Factory healthy",
            detail: health.version ? `v${health.version}` : "SQLite & plugins OK",
          }
        : {
            dot: "bg-[#F87171]",
            label: "Factory degraded",
            detail: health.sqlite?.ok === false ? "SQLite issue" : "Plugin check failing",
          };
    }
    if (capacity?.preemption?.preempted) {
      return {
        dot: "bg-[#F87171]",
        label: "Host preempted",
        detail: capacity.preemption.reason || "Admission paused",
      };
    }
    if (capacity) {
      return {
        dot: "bg-[#34D399]",
        label: "Factory ready",
        detail: `${capacity.active_runs} active sandbox${capacity.active_runs === 1 ? "" : "es"}`,
      };
    }
    return {
      dot: "bg-[#71717A]",
      label: "Syncing host",
      detail: "Awaiting telemetry",
    };
  }, [health, capacity]);

  // Empty/Auth State: Clean single-card centered sign-in screen when authentication is required
  if (authRequired) {
    return (
      <div
        data-testid="sign-in-screen"
        className="flex min-h-screen flex-col items-center justify-center bg-[#0A0A0B] px-4 py-8 text-[#EDEDED]"
      >
        <SignInCard
          title="Software Factory"
          authError={authError}
          tokenInput={tokenInput}
          hasStoredToken={hasStoredToken}
          submitting={authSubmitting}
          showWebAuthnButton={showWebAuthnButton}
          webauthnSubmitting={webauthnSubmitting}
          canClose={false}
          onTokenChange={setTokenInput}
          onSubmit={(e) => void handleTokenSubmit(e)}
          onWebAuthnSignIn={() => void handleWebAuthnSignIn()}
        />
      </div>
    );
  }

  const renderSidebarContent = () => (
    <>
      {/* Project Name + Repo */}
      <div className="flex items-center gap-3 border-b border-[#26262A] px-4 py-4">
        <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-[#26262A] bg-[#131316] text-[#B4F224]">
          <TerminalSquare className="h-4 w-4" />
        </div>
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-semibold tracking-tight text-[#EDEDED]">
            {projectName}
          </p>
          <p className="truncate font-mono text-[11px] text-[#71717A]">
            {projectRepo}
          </p>
        </div>
      </div>

      {/* Navigation */}
      <nav
        aria-label="Control plane sections"
        className="flex-1 space-y-1 px-2.5 py-3"
      >
        {NAV_ITEMS.map((item) => {
          const Icon = item.icon;
          const active = item.id === activeSection;
          const showWaitingCount =
            item.id === "runs" && waitingHumanRuns.length > 0;
          return (
            <button
              key={item.id}
              type="button"
              onClick={() => handleSelectNav(item.id)}
              aria-label={item.ariaLabel}
              aria-current={active ? "page" : undefined}
              className={`flex w-full items-center justify-between gap-2.5 rounded-lg px-3 py-2 text-left text-xs font-medium transition-colors ${
                active
                  ? "border border-[#26262A] bg-[#18181B] text-[#EDEDED]"
                  : "border border-transparent text-[#A1A1AA] hover:bg-[#131316] hover:text-[#EDEDED]"
              }`}
            >
              <span className="flex min-w-0 items-center gap-2.5">
                <Icon
                  className={`h-4 w-4 shrink-0 ${
                    active ? "text-[#B4F224]" : "text-[#71717A]"
                  }`}
                />
                <span className="truncate">{item.label}</span>
              </span>
              {showWaitingCount && (
                <span className="rounded-full bg-[#B4F224] px-1.5 py-0.5 font-mono text-[10px] font-bold tabular-nums leading-none text-[#0A0A0B]">
                  {waitingHumanRuns.length}
                </span>
              )}
            </button>
          );
        })}
      </nav>

      {/* Bottom Factory Health Dot + Queue Pause/Resume Button */}
      <div className="space-y-3 border-t border-[#26262A] px-3.5 py-3.5">
        <div
          data-testid="factory-health-indicator"
          className="flex items-center justify-between gap-2"
        >
          <div className="flex min-w-0 items-center gap-2">
            <span
              className={`h-2 w-2 shrink-0 rounded-full ${factoryHealthInfo.dot}`}
            />
            <div className="min-w-0">
              <div className="truncate text-xs font-medium text-[#EDEDED]">
                {factoryHealthInfo.label}
              </div>
              <div className="truncate font-mono text-[10px] text-[#71717A]">
                {factoryHealthInfo.detail}
              </div>
            </div>
          </div>
        </div>

        <button
          type="button"
          disabled={!capacity || !isOperator || queueBusy}
          onClick={() => void handleToggleQueue()}
          className={`flex w-full items-center justify-center gap-1.5 rounded-lg border px-3 py-2 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-40 ${
            capacity?.queue_paused
              ? "border-[#34D399]/35 bg-[#34D399]/10 text-[#34D399] hover:bg-[#34D399]/20"
              : "border-[#26262A] bg-[#131316] text-[#EDEDED] hover:border-[#3F3F46] hover:bg-[#18181B]"
          }`}
        >
          {capacity?.queue_paused ? (
            <>
              <PlayCircle className="h-3.5 w-3.5" />
              <span>{queueBusy ? "Resuming..." : "Resume Queue"}</span>
            </>
          ) : (
            <>
              <PauseCircle className="h-3.5 w-3.5 text-[#FBBF24]" />
              <span>{queueBusy ? "Pausing..." : "Pause Queue"}</span>
            </>
          )}
        </button>

        {queueActionError && (
          <p className="text-[11px] text-[#F87171]">{queueActionError}</p>
        )}
      </div>
    </>
  );

  return (
    <div className="flex min-h-screen bg-[#0A0A0B] text-[#EDEDED]">
      {/* Desktop Left Sidebar */}
      <aside className="hidden w-60 shrink-0 flex-col border-r border-[#26262A] bg-[#0E0E10] lg:sticky lg:top-0 lg:flex lg:h-screen lg:overflow-y-auto">
        {renderSidebarContent()}
      </aside>

      {/* Mobile Drawer */}
      {mobileNavOpen && (
        <div className="fixed inset-0 z-50 flex lg:hidden">
          <div
            className="fixed inset-0 bg-[#0A0A0B]/80"
            onClick={() => setMobileNavOpen(false)}
          />
          <aside className="relative z-10 flex w-64 max-w-[85vw] flex-col border-r border-[#26262A] bg-[#0E0E10]">
            <div className="flex items-center justify-end border-b border-[#26262A] px-3 py-2">
              <button
                type="button"
                aria-label="Close navigation menu"
                onClick={() => setMobileNavOpen(false)}
                className="rounded-md p-1.5 text-[#71717A] hover:bg-[#18181B] hover:text-[#EDEDED]"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            {renderSidebarContent()}
          </aside>
        </div>
      )}

      {/* Main Column */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Top Bar: Search (Cmd+K), Live-Activity, Total Spend This Week, Operator Menu */}
        <header className="flex min-h-14 flex-wrap items-center justify-between gap-2.5 border-b border-[#26262A] bg-[#0A0A0B] px-4 py-2 sm:px-6">
          <div className="flex min-w-0 items-center gap-2.5">
            <button
              type="button"
              onClick={() => setMobileNavOpen(true)}
              aria-label="Open navigation menu"
              className="rounded-lg border border-[#26262A] bg-[#131316] p-1.5 text-[#A1A1AA] hover:border-[#3F3F46] hover:text-[#EDEDED] lg:hidden"
            >
              <Menu className="h-4 w-4" />
            </button>

            {/* Cmd+K Search Trigger */}
            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              aria-label="Open command palette"
              className="inline-flex items-center gap-2 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 text-xs text-[#71717A] transition-colors hover:border-[#3F3F46] hover:text-[#A1A1AA] sm:w-64 sm:justify-between"
            >
              <span className="flex items-center gap-2 truncate">
                <Search className="h-3.5 w-3.5 shrink-0 text-[#71717A]" />
                <span className="truncate">Search or command...</span>
              </span>
              <kbd className="hidden rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 font-mono text-[10px] text-[#71717A] sm:inline-block">
                ⌘K
              </kbd>
            </button>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {/* Total Spend This Week / Subscription Usage */}
            <div
              data-testid="weekly-spend-pill"
              title="Estimated spend across runs created in the last 7 days or live subscription usage"
              className="hidden items-center gap-1.5 rounded-full border border-[#26262A] bg-[#131316] px-3 py-1 font-mono text-[11px] tabular-nums sm:inline-flex"
            >
              <span className="text-[#71717A]">
                {weeklySpendUSD <= 0 && subscriptions.length > 0
                  ? "Quota"
                  : "7d spend"}
              </span>
              <span className="font-medium text-[#EDEDED]">
                {formatCostOrSubscription(weeklySpendUSD, subscriptions, {
                  includeUsage: true,
                })}
              </span>
            </div>

            {/* Live SSE Connection Pill */}
            <div
              data-testid="sse-status-pill"
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium ${ssePill.classes}`}
              title={
                stream.lastEventId !== null
                  ? `Last Event ID: ${stream.lastEventId}`
                  : "Awaiting SSE events"
              }
            >
              <span className={`h-1.5 w-1.5 rounded-full ${ssePill.dot}`} />
              <Radio className="h-3 w-3" />
              <span>{ssePill.label}</span>
              {stream.lastEventId !== null && (
                <span className="font-mono text-[10px] tabular-nums opacity-80">
                  #{stream.lastEventId}
                </span>
              )}
            </div>

            {/* Live Queue Status Badge */}
            <div
              data-testid="queue-status-badge"
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium ${queueBadge.classes}`}
            >
              <QueueIcon className="h-3 w-3" />
              <span>Queue: {queueBadge.label}</span>
            </div>

            {/* Active Sandbox Mode Pill */}
            {health?.sandbox_mode && (
              <div
                data-testid="sandbox-mode-badge"
                title={
                  health.sandbox_mode === "host"
                    ? "Runs execute directly in the host git worktree (no container)"
                    : "Runs execute inside isolated sandbox containers"
                }
                className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 font-mono text-[11px] font-medium ${
                  health.sandbox_mode === "host"
                    ? "border-[#26262A] bg-[#18181B] text-[#EDEDED]"
                    : "border-[#26262A] bg-[#131316] text-[#A1A1AA]"
                }`}
              >
                <span>
                  Sandbox: {health.sandbox_mode === "host" ? "Host" : "Container"}
                </span>
              </div>
            )}

            {/* Factory Assistant Chat Drawer Toggle */}
            <button
              type="button"
              data-testid="chat-drawer-toggle"
              aria-label="Toggle Factory Assistant"
              aria-expanded={chatOpen}
              onClick={() => setChatOpen((prev) => !prev)}
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium transition-colors ${
                chatOpen
                  ? "border-[#B4F224]/50 bg-[#B4F224]/15 text-[#B4F224]"
                  : "border-[#26262A] bg-[#131316] text-[#EDEDED] hover:border-[#B4F224]/40 hover:text-[#B4F224]"
              }`}
            >
              <MessageSquare className="h-3.5 w-3.5 text-[#B4F224]" />
              <span>Ask AI</span>
            </button>

            {/* Operator Menu / Sign In */}
            {principal ? (
              <div ref={operatorMenuRef} className="relative">
                <button
                  type="button"
                  data-testid="operator-identity"
                  aria-expanded={operatorMenuOpen}
                  aria-haspopup="menu"
                  onClick={() => setOperatorMenuOpen((prev) => !prev)}
                  className="inline-flex items-center gap-1.5 rounded-full border border-[#26262A] bg-[#131316] px-2.5 py-1 text-xs text-[#EDEDED] transition-colors hover:border-[#3F3F46]"
                >
                  <UserCheck className="h-3.5 w-3.5 text-[#B4F224]" />
                  <span className="font-mono text-[11px] font-medium">
                    {principal.actor_id}
                  </span>
                  <span className="rounded bg-[#18181B] px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wider text-[#A1A1AA]">
                    {principal.role}
                  </span>
                  <ChevronDown className="h-3 w-3 text-[#71717A]" />
                </button>

                {operatorMenuOpen && (
                  <div
                    role="menu"
                    className="absolute right-0 z-40 mt-2 w-52 overflow-hidden rounded-xl border border-[#3F3F46] bg-[#18181B] py-1 shadow-[0_16px_32px_-8px_rgba(0,0,0,0.75)]"
                  >
                    <div className="border-b border-[#26262A] px-3 py-2 text-[11px] text-[#71717A]">
                      Signed in as{" "}
                      <span className="font-mono text-[#EDEDED]">
                        {principal.actor_id}
                      </span>
                    </div>
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        setOperatorMenuOpen(false);
                        setSubmitModalOpen(true);
                      }}
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-[#EDEDED] hover:bg-[#26262A]"
                    >
                      <Plus className="h-3.5 w-3.5 text-[#B4F224]" />
                      <span>Submit New Task</span>
                    </button>
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        setOperatorMenuOpen(false);
                        setRunsRefreshTick((n) => n + 1);
                        void refreshSnapshot();
                      }}
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-[#A1A1AA] hover:bg-[#26262A] hover:text-[#EDEDED]"
                    >
                      <RefreshCw className="h-3.5 w-3.5" />
                      <span>Resync Snapshot</span>
                    </button>
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        setOperatorMenuOpen(false);
                        handleSelectNav("settings");
                      }}
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-[#A1A1AA] hover:bg-[#26262A] hover:text-[#EDEDED]"
                    >
                      <Settings className="h-3.5 w-3.5" />
                      <span>Project Settings</span>
                    </button>
                    <div className="my-1 border-t border-[#26262A]" />
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => void handleSignOut()}
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-[#F87171] hover:bg-[#F87171]/10"
                    >
                      <LogOut className="h-3.5 w-3.5" />
                      <span>Sign out</span>
                    </button>
                  </div>
                )}
              </div>
            ) : (
              <button
                type="button"
                onClick={() => setAuthModalOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-full border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-3 py-1 text-xs font-medium text-[#FBBF24] hover:bg-[#FBBF24]/20"
              >
                <KeyRound className="h-3.5 w-3.5" />
                <span>Sign in</span>
              </button>
            )}
          </div>
        </header>

        {/* Persistent "Needs your attention" strip whenever any run is waiting_human */}
        {waitingHumanRuns.length > 0 && (
          <div
            data-testid="attention-strip"
            role="region"
            aria-label="Needs your attention"
            className="flex flex-wrap items-center justify-between gap-3 border-b border-[#B4F224]/35 bg-[#B4F224]/[0.08] px-4 py-2.5 sm:px-6"
          >
            <div className="flex min-w-0 items-center gap-2.5">
              <MessageSquareWarning className="h-4 w-4 shrink-0 text-[#B4F224]" />
              <span
                data-testid="attention-strip-count"
                className="rounded-full bg-[#B4F224] px-2 py-0.5 font-mono text-[11px] font-bold tabular-nums text-[#0A0A0B]"
              >
                {waitingHumanRuns.length}
              </span>
              <span className="text-xs font-semibold text-[#EDEDED]">
                Needs your attention
              </span>
              <span className="hidden text-xs text-[#A1A1AA] md:inline">
                Human input or approval required to unblock paused pipeline work
              </span>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              {waitingHumanRuns.slice(0, 3).map((r) => (
                <button
                  key={r.id}
                  type="button"
                  onClick={() => handleSelectRun(r.id)}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-2.5 py-1 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47]"
                >
                  <span className="font-mono tabular-nums">
                    Review #{r.issue_number}
                  </span>
                  {r.issue_title && (
                    <span className="hidden max-w-[180px] truncate font-normal sm:inline">
                      · {r.issue_title}
                    </span>
                  )}
                  <ArrowRight className="h-3 w-3 shrink-0" />
                </button>
              ))}
              {waitingHumanRuns.length > 3 && (
                <button
                  type="button"
                  onClick={() => handleSelectNav("runs")}
                  className="rounded-lg border border-[#B4F224]/45 bg-[#131316] px-2.5 py-1 font-mono text-[11px] text-[#B4F224] hover:border-[#B4F224]"
                >
                  +{waitingHumanRuns.length - 3} more
                </button>
              )}
            </div>
          </div>
        )}

        {/* Main Content Slot */}
        <main className="flex-1 overflow-y-auto px-4 py-5 sm:px-6">
          <div className="mx-auto max-w-[1440px] space-y-5">
            {ghCheck && !ghCheck.ok && (
              <div
                role="alert"
                className="flex items-center gap-3 rounded-xl border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-4 py-3 text-xs text-[#FBBF24]"
              >
                <ShieldAlert className="h-4 w-4 shrink-0" />
                <div>
                  <span className="font-semibold">GitHub Token Warning:</span>{" "}
                  {ghCheck.message}
                </div>
              </div>
            )}
            {ghCheck?.ok &&
              labelsCheck &&
              !labelsCheck.ok &&
              (labelsCheck.missing?.length ?? 0) > 0 && (
                <div
                  role="alert"
                  className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-4 py-3 text-xs text-[#FBBF24]"
                >
                  <div className="flex items-center gap-3">
                    <ShieldAlert className="h-4 w-4 shrink-0" />
                    <div>
                      <span className="font-semibold">
                        Missing GitHub Labels:
                      </span>{" "}
                      {labelsCheck.missing?.join(", ")}
                    </div>
                  </div>
                  <button
                    type="button"
                    disabled={creatingLabels}
                    onClick={() => void handleCreateLabels()}
                    className="rounded-lg bg-[#B4F224] px-3 py-1.5 text-xs font-semibold text-[#09090B] transition-colors hover:bg-[#c6fa47] disabled:opacity-50"
                  >
                    {creatingLabels ? "Creating..." : "Make them right now"}
                  </button>
                </div>
              )}
            {health?.sandbox_mode !== "host" && (
              <SandboxImageBanner
                status={sandboxStatus}
                principal={principal}
                building={sandboxBuilding}
                buildError={sandboxBuildError}
                onBuildNow={() => void handleBuildSandbox()}
              />
            )}

            {snapshotError && (
              <div className="rounded-xl border border-[#F87171]/35 bg-[#F87171]/10 px-4 py-3 text-xs text-[#F87171]">
                {snapshotError}
              </div>
            )}

            {/* Concise Screen Header */}
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[#26262A] pb-4">
              <div>
                <h1 className="text-lg font-semibold tracking-tight text-[#EDEDED]">
                  {activeNav.title}
                </h1>
                <p className="mt-0.5 text-xs text-[#71717A]">
                  {activeNav.subtitle}
                </p>
              </div>
              <button
                type="button"
                onClick={() => {
                  setRunsRefreshTick((n) => n + 1);
                  void refreshSnapshot();
                }}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#26262A] bg-[#131316] px-3 py-1.5 text-xs font-medium text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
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
                  onSelectRun={handleSelectRun}
                  onRunUpdated={() => {
                    setRunsRefreshTick((n) => n + 1);
                    void refreshSnapshot();
                  }}
                />
              ) : (
                <RunsPage
                  runs={runs}
                  onSelectRun={handleSelectRun}
                  refreshTrigger={runsRefreshTick}
                  crew={configData?.config?.crew ?? null}
                  onNewTask={() => setSubmitModalOpen(true)}
                />
              ))}

            {activeSection === "crew-config" && (
              <CrewConfigPage
                principal={principal}
                view="crew"
                onConfigUpdated={() => void refreshSnapshot()}
                onCapacityChanged={() => void refreshSnapshot()}
              />
            )}

            {activeSection === "plugins" && <PluginsPage />}

            {activeSection === "retro" && <RetroPage principal={principal} />}

            {activeSection === "capacity" && (
              <CapacityPage
                principal={principal}
                refreshTrigger={runsRefreshTick}
                runs={runs}
                onCapacityChanged={() => void refreshSnapshot()}
                onSelectRun={handleSelectRun}
              />
            )}

            {activeSection === "settings" && (
              <CrewConfigPage
                principal={principal}
                view="settings"
                onConfigUpdated={() => void refreshSnapshot()}
                onCapacityChanged={() => void refreshSnapshot()}
              />
            )}
          </div>
        </main>
      </div>

      {/* Cmd+K Command Palette */}
      <CommandPalette
        open={paletteOpen}
        runs={runs}
        queuePaused={Boolean(capacity?.queue_paused)}
        canToggleQueue={Boolean(capacity && isOperator)}
        onClose={() => setPaletteOpen(false)}
        onSelectRun={handleSelectRun}
        onNavigate={handleSelectNav}
        onToggleQueue={handleToggleQueue}
        onOpenSubmitTask={() => setSubmitModalOpen(true)}
        onOpenChat={() => setChatOpen(true)}
        onResync={() => {
          setRunsRefreshTick((n) => n + 1);
          void refreshSnapshot();
        }}
      />

      {/* Submit Task Modal */}
      <SubmitTaskModal
        open={submitModalOpen}
        onClose={() => setSubmitModalOpen(false)}
        onSubmitted={handleTaskSubmitted}
      />

      {/* Factory Assistant Chat Drawer */}
      <ChatDrawer
        open={chatOpen}
        onClose={() => setChatOpen(false)}
        onSelectRun={handleSelectRun}
        actorId={principal?.actor_id ?? null}
      />

      {/* Optional Sign-In Modal (when auth isn't hard-enforced yet or user clicks top-bar Sign in) */}
      {authModalOpen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby="operator-auth-title"
          className="fixed inset-0 z-50 flex items-center justify-center bg-[#0A0A0B]/85 p-4 backdrop-blur-xs"
        >
          <SignInCard
            title="Operator Sign In"
            authError={authError}
            tokenInput={tokenInput}
            hasStoredToken={hasStoredToken}
            submitting={authSubmitting}
            showWebAuthnButton={showWebAuthnButton}
            webauthnSubmitting={webauthnSubmitting}
            canClose={!authRequired}
            onTokenChange={setTokenInput}
            onSubmit={(e) => void handleTokenSubmit(e)}
            onWebAuthnSignIn={() => void handleWebAuthnSignIn()}
            onClose={() => setAuthModalOpen(false)}
          />
        </div>
      )}
    </div>
  );
}

export default App;
