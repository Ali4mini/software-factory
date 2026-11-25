import { KeyboardEvent, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  Bot,
  CornerDownLeft,
  Cpu,
  History,
  MessageSquare,
  PauseCircle,
  PlayCircle,
  Plug,
  Plus,
  RefreshCw,
  Search,
  Settings,
} from "lucide-react";
import { Run } from "../api/client";
import { runStatusDotClass, runStatusLabel } from "../utils/format";

export type PaletteSectionId =
  | "runs"
  | "crew-config"
  | "plugins"
  | "retro"
  | "capacity"
  | "settings";

export interface CommandPaletteProps {
  open: boolean;
  runs: Run[];
  queuePaused: boolean;
  canToggleQueue: boolean;
  onClose: () => void;
  onSelectRun: (runId: string) => void;
  onNavigate: (section: PaletteSectionId) => void;
  onToggleQueue: () => Promise<void> | void;
  onOpenSubmitTask: () => void;
  onOpenChat?: () => void;
  onResync: () => void;
}

interface PaletteEntry {
  id: string;
  group: "Actions" | "Navigate" | "Runs";
  label: string;
  secondary?: string;
  badge?: string;
  dotClass?: string;
  accent?: boolean;
  disabled?: boolean;
  icon?: typeof Search;
  onExecute: () => void;
}

export function CommandPalette({
  open,
  runs,
  queuePaused,
  canToggleQueue,
  onClose,
  onSelectRun,
  onNavigate,
  onToggleQueue,
  onOpenSubmitTask,
  onOpenChat,
  onResync,
}: CommandPaletteProps) {
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const inputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (open) {
      setQuery("");
      setActiveIndex(0);
      setTimeout(() => inputRef.current?.focus(), 0);
    }
  }, [open]);

  const entries = useMemo<PaletteEntry[]>(() => {
    const q = query.trim().toLowerCase();

    const actionEntries: PaletteEntry[] = [
      {
        id: "action-submit",
        group: "Actions",
        label: "Submit New Task",
        secondary: "Create backing GitHub issue & queue run",
        icon: Plus,
        accent: true,
        onExecute: () => {
          onClose();
          onOpenSubmitTask();
        },
      },
      {
        id: "action-queue",
        group: "Actions",
        label: queuePaused ? "Resume Queue" : "Pause Queue",
        secondary: canToggleQueue
          ? "Toggle new sandbox admission"
          : "Operator role required",
        icon: queuePaused ? PlayCircle : PauseCircle,
        disabled: !canToggleQueue,
        onExecute: () => {
          if (!canToggleQueue) return;
          onClose();
          void onToggleQueue();
        },
      },
      {
        id: "action-resync",
        group: "Actions",
        label: "Resync Snapshot",
        secondary: "Refresh live control-plane state",
        icon: RefreshCw,
        onExecute: () => {
          onClose();
          onResync();
        },
      },
      ...(onOpenChat
        ? [
            {
              id: "action-chat",
              group: "Actions" as const,
              label: "Open Factory Assistant",
              secondary: "Ask AI about runs, failures, capacity & knobs",
              icon: MessageSquare,
              onExecute: () => {
                onClose();
                onOpenChat();
              },
            },
          ]
        : []),
    ];

    const navEntries: PaletteEntry[] = [
      {
        id: "nav-runs",
        group: "Navigate",
        label: "Go to Runs",
        secondary: "Live queue & pipeline history",
        icon: Activity,
        onExecute: () => {
          onClose();
          onNavigate("runs");
        },
      },
      {
        id: "nav-crew",
        group: "Navigate",
        label: "Go to Crew & Config",
        secondary: "Agent roles, harnesses & runtime knobs",
        icon: Bot,
        onExecute: () => {
          onClose();
          onNavigate("crew-config");
        },
      },
      {
        id: "nav-plugins",
        group: "Navigate",
        label: "Go to Plugins",
        secondary: "Installed manifests & health",
        icon: Plug,
        onExecute: () => {
          onClose();
          onNavigate("plugins");
        },
      },
      {
        id: "nav-retro",
        group: "Navigate",
        label: "Go to Retro",
        secondary: "Failure clusters & weekly PR cap",
        icon: History,
        onExecute: () => {
          onClose();
          onNavigate("retro");
        },
      },
      {
        id: "nav-capacity",
        group: "Navigate",
        label: "Go to Queue & Capacity",
        secondary: "Host load, sandboxes & 30d spend",
        icon: Cpu,
        onExecute: () => {
          onClose();
          onNavigate("capacity");
        },
      },
      {
        id: "nav-settings",
        group: "Navigate",
        label: "Go to Settings",
        secondary: "Project, verify, sandbox & risk policy",
        icon: Settings,
        onExecute: () => {
          onClose();
          onNavigate("settings");
        },
      },
    ];

    const runEntries: PaletteEntry[] = runs.slice(0, 25).map((run) => ({
      id: `run-${run.id}`,
      group: "Runs",
      label: `#${run.issue_number} ${run.issue_title || run.id}`,
      secondary: `${run.id} · ${run.branch}`,
      badge: runStatusLabel(run.status),
      dotClass: runStatusDotClass(run.status),
      accent: run.status === "waiting_human",
      onExecute: () => {
        onClose();
        onSelectRun(run.id);
      },
    }));

    const all = [...runEntries, ...actionEntries, ...navEntries];
    if (!q) {
      return all;
    }
    return all.filter((item) => {
      const hay = `${item.label} ${item.secondary ?? ""} ${item.badge ?? ""} ${item.group}`.toLowerCase();
      return hay.includes(q);
    });
  }, [
    query,
    runs,
    queuePaused,
    canToggleQueue,
    onClose,
    onOpenSubmitTask,
    onOpenChat,
    onToggleQueue,
    onResync,
    onNavigate,
    onSelectRun,
  ]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query]);

  if (!open) {
    return null;
  }

  const boundedIndex =
    entries.length === 0 ? -1 : Math.min(activeIndex, entries.length - 1);

  const handleKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
      return;
    }
    if (entries.length === 0) return;

    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActiveIndex((prev) => (prev + 1) % entries.length);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActiveIndex((prev) => (prev - 1 + entries.length) % entries.length);
    } else if (e.key === "Enter" && boundedIndex >= 0) {
      e.preventDefault();
      const chosen = entries[boundedIndex];
      if (!chosen.disabled) {
        chosen.onExecute();
      }
    }
  };

  const groups: Array<"Runs" | "Actions" | "Navigate"> = [
    "Runs",
    "Actions",
    "Navigate",
  ];

  let runningFlatIndex = -1;

  return (
    <div
      data-testid="command-palette"
      role="dialog"
      aria-modal="true"
      aria-label="Command palette"
      onKeyDown={handleKeyDown}
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          onClose();
        }
      }}
      className="fixed inset-0 z-50 flex items-start justify-center bg-[#0A0A0B]/80 px-4 pt-[12vh] backdrop-blur-xs"
    >
      <div className="w-full max-w-xl overflow-hidden rounded-xl border border-[#3F3F46] bg-[#18181B] shadow-[0_16px_32px_-8px_rgba(0,0,0,0.75)]">
        {/* Search Input Row */}
        <div className="flex items-center gap-3 border-b border-[#26262A] bg-[#0E0E10] px-4 py-3">
          <Search className="h-4 w-4 shrink-0 text-[#71717A]" />
          <input
            ref={inputRef}
            type="text"
            aria-label="Command palette search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Jump to run, pause queue, switch screen, or submit task..."
            className="w-full bg-transparent text-sm text-[#EDEDED] placeholder:text-[#71717A] focus:outline-none"
          />
          <kbd className="rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 font-mono text-[10px] text-[#71717A]">
            ESC
          </kbd>
        </div>

        {/* Results */}
        <div className="max-h-96 overflow-y-auto p-2">
          {entries.length === 0 ? (
            <div className="px-4 py-8 text-center text-xs text-[#71717A]">
              No matching runs or commands.
            </div>
          ) : (
            groups.map((group) => {
              const groupItems = entries.filter((e) => e.group === group);
              if (groupItems.length === 0) return null;
              return (
                <div key={group} className="mb-2 last:mb-0">
                  <div className="px-2.5 py-1 font-mono text-[10px] font-medium uppercase tracking-wider text-[#71717A]">
                    {group}
                  </div>
                  <div className="space-y-0.5">
                    {groupItems.map((item) => {
                      runningFlatIndex += 1;
                      const isSelected = runningFlatIndex === boundedIndex;
                      const Icon = item.icon;
                      return (
                        <button
                          key={item.id}
                          type="button"
                          disabled={item.disabled}
                          onMouseEnter={() => {
                            const idx = entries.findIndex(
                              (e) => e.id === item.id
                            );
                            if (idx !== -1) setActiveIndex(idx);
                          }}
                          onClick={() => {
                            if (!item.disabled) item.onExecute();
                          }}
                          className={`flex w-full items-center justify-between gap-3 rounded-lg px-3 py-2 text-left transition-colors ${
                            isSelected
                              ? "bg-[#26262A] text-[#EDEDED]"
                              : "text-[#A1A1AA] hover:bg-[#26262A]/60 hover:text-[#EDEDED]"
                          } ${item.disabled ? "cursor-not-allowed opacity-45" : ""}`}
                        >
                          <div className="flex min-w-0 items-center gap-2.5">
                            {item.dotClass ? (
                              <span
                                className={`h-2 w-2 shrink-0 rounded-full ${item.dotClass}`}
                              />
                            ) : Icon ? (
                              <Icon
                                className={`h-4 w-4 shrink-0 ${
                                  item.accent ? "text-[#B4F224]" : "text-[#71717A]"
                                }`}
                              />
                            ) : null}
                            <div className="min-w-0">
                              <div className="truncate text-xs font-medium text-[#EDEDED]">
                                {item.label}
                              </div>
                              {item.secondary && (
                                <div className="truncate font-mono text-[11px] text-[#71717A]">
                                  {item.secondary}
                                </div>
                              )}
                            </div>
                          </div>

                          <div className="flex shrink-0 items-center gap-2">
                            {item.badge && (
                              <span
                                className={`rounded-full border px-2 py-0.5 font-mono text-[10px] ${
                                  item.accent
                                    ? "border-[#B4F224]/45 bg-[#B4F224]/15 text-[#B4F224]"
                                    : "border-[#26262A] bg-[#131316] text-[#A1A1AA]"
                                }`}
                              >
                                {item.badge}
                              </span>
                            )}
                            {isSelected && (
                              <CornerDownLeft className="h-3.5 w-3.5 text-[#B4F224]" />
                            )}
                          </div>
                        </button>
                      );
                    })}
                  </div>
                </div>
              );
            })
          )}
        </div>

        {/* Footer hints */}
        <div className="flex items-center justify-between border-t border-[#26262A] bg-[#131316] px-4 py-2 font-mono text-[10px] text-[#71717A]">
          <div className="flex items-center gap-3">
            <span>↑↓ navigate</span>
            <span>↵ select</span>
            <span>esc close</span>
          </div>
          <span>Cmd+K</span>
        </div>
      </div>
    </div>
  );
}
