import { useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  Bot,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  Loader2,
  Terminal,
  X,
  XCircle,
} from "lucide-react";
import { LiveLogEntry } from "../api/client";
import { useLiveLogStream } from "../hooks/useLiveLogStream";
import { formatTokenCount } from "../utils/format";

export interface LiveAgentDrawerProps {
  runId: string;
  issueTitle?: string;
  onClose: () => void;
}

interface ParsedActivityItem {
  id: string;
  kind:
    | "system"
    | "agent_message"
    | "reasoning"
    | "command"
    | "tool"
    | "usage"
    | "stderr"
    | "raw";
  title?: string;
  text?: string;
  command?: string;
  output?: string;
  status?: "in_progress" | "completed" | "failed";
  exitCode?: number | null;
  timestamp: string;
  usage?: {
    input?: number;
    cached?: number;
    output?: number;
  };
}

function parseLiveEntriesToActivity(entries: LiveLogEntry[]): ParsedActivityItem[] {
  const items: ParsedActivityItem[] = [];
  const itemIndexByItemId = new Map<string, number>();

  for (const entry of entries) {
    if (entry.stream === "system") {
      items.push({
        id: `sys-${entry.seq}`,
        kind: "system",
        text: entry.text,
        timestamp: entry.timestamp,
      });
      continue;
    }

    if (entry.stream === "stderr") {
      items.push({
        id: `err-${entry.seq}`,
        kind: "stderr",
        text: entry.text,
        timestamp: entry.timestamp,
      });
      continue;
    }

    const trimmed = entry.text.trim();
    if (!trimmed.startsWith("{")) {
      items.push({
        id: `raw-${entry.seq}`,
        kind: "raw",
        text: entry.text,
        timestamp: entry.timestamp,
      });
      continue;
    }

    let obj: Record<string, unknown>;
    try {
      obj = JSON.parse(trimmed) as Record<string, unknown>;
    } catch {
      items.push({
        id: `raw-${entry.seq}`,
        kind: "raw",
        text: entry.text,
        timestamp: entry.timestamp,
      });
      continue;
    }

    const evType = typeof obj.type === "string" ? obj.type : "";

    // Codex CLI JSONL events
    if (evType === "thread.started") {
      const tid = typeof obj.thread_id === "string" ? obj.thread_id : "";
      items.push({
        id: `codex-thread-${entry.seq}`,
        kind: "system",
        text: tid ? `Session started (${tid})` : "Session started",
        timestamp: entry.timestamp,
      });
      continue;
    }
    if (evType === "turn.started") {
      items.push({
        id: `codex-turn-start-${entry.seq}`,
        kind: "system",
        text: "Turn started",
        timestamp: entry.timestamp,
      });
      continue;
    }
    if (evType === "turn.completed") {
      const usage = obj.usage as Record<string, unknown> | undefined;
      if (usage && typeof usage === "object") {
        items.push({
          id: `codex-usage-${entry.seq}`,
          kind: "usage",
          timestamp: entry.timestamp,
          usage: {
            input:
              typeof usage.input_tokens === "number"
                ? usage.input_tokens
                : undefined,
            cached:
              typeof usage.cached_input_tokens === "number"
                ? usage.cached_input_tokens
                : typeof usage.cached_tokens === "number"
                  ? usage.cached_tokens
                  : undefined,
            output:
              typeof usage.output_tokens === "number"
                ? usage.output_tokens
                : undefined,
          },
        });
      }
      continue;
    }

    if (
      (evType === "item.started" ||
        evType === "item.updated" ||
        evType === "item.completed") &&
      obj.item &&
      typeof obj.item === "object"
    ) {
      const item = obj.item as Record<string, unknown>;
      const itemId = typeof item.id === "string" ? item.id : `seq-${entry.seq}`;
      const itemType = typeof item.type === "string" ? item.type : "";
      const itemStatus =
        item.status === "failed"
          ? "failed"
          : item.status === "in_progress"
            ? "in_progress"
            : evType === "item.completed"
              ? "completed"
              : "in_progress";

      if (itemType === "agent_message" || itemType === "message") {
        const text =
          typeof item.text === "string"
            ? item.text
            : typeof item.message === "string"
              ? item.message
              : "";
        if (text) {
          const parsed: ParsedActivityItem = {
            id: `msg-${itemId}`,
            kind: "agent_message",
            text,
            status: itemStatus,
            timestamp: entry.timestamp,
          };
          const existingIdx = itemIndexByItemId.get(itemId);
          if (existingIdx !== undefined) {
            items[existingIdx] = parsed;
          } else {
            itemIndexByItemId.set(itemId, items.length);
            items.push(parsed);
          }
          continue;
        }
      }

      if (itemType === "reasoning") {
        const text = typeof item.text === "string" ? item.text : "";
        if (text) {
          const parsed: ParsedActivityItem = {
            id: `reason-${itemId}`,
            kind: "reasoning",
            text,
            status: itemStatus,
            timestamp: entry.timestamp,
          };
          const existingIdx = itemIndexByItemId.get(itemId);
          if (existingIdx !== undefined) {
            items[existingIdx] = parsed;
          } else {
            itemIndexByItemId.set(itemId, items.length);
            items.push(parsed);
          }
          continue;
        }
      }

      if (itemType === "command_execution") {
        const command =
          typeof item.command === "string" ? item.command : "(command)";
        const output =
          typeof item.aggregated_output === "string"
            ? item.aggregated_output
            : "";
        const exitCode =
          typeof item.exit_code === "number" ? item.exit_code : null;
        const parsed: ParsedActivityItem = {
          id: `cmd-${itemId}`,
          kind: "command",
          command,
          output,
          exitCode,
          status:
            exitCode !== null && exitCode !== 0 ? "failed" : itemStatus,
          timestamp: entry.timestamp,
        };
        const existingIdx = itemIndexByItemId.get(itemId);
        if (existingIdx !== undefined) {
          items[existingIdx] = parsed;
        } else {
          itemIndexByItemId.set(itemId, items.length);
          items.push(parsed);
        }
        continue;
      }

      if (itemType === "mcp_tool_call" || itemType === "tool_call") {
        const toolName =
          typeof item.tool === "string"
            ? item.tool
            : typeof item.name === "string"
              ? item.name
              : "tool";
        const parsed: ParsedActivityItem = {
          id: `tool-${itemId}`,
          kind: "tool",
          title: toolName,
          output: JSON.stringify(item, null, 2),
          status: itemStatus,
          timestamp: entry.timestamp,
        };
        const existingIdx = itemIndexByItemId.get(itemId);
        if (existingIdx !== undefined) {
          items[existingIdx] = parsed;
        } else {
          itemIndexByItemId.set(itemId, items.length);
          items.push(parsed);
        }
        continue;
      }
    }

    // Claude stream-json events
    if (evType === "assistant" && obj.message && typeof obj.message === "object") {
      const msg = obj.message as Record<string, unknown>;
      const content = Array.isArray(msg.content) ? msg.content : [];
      for (let i = 0; i < content.length; i++) {
        const block = content[i] as Record<string, unknown>;
        if (!block || typeof block !== "object") continue;
        if (block.type === "text" && typeof block.text === "string") {
          items.push({
            id: `claude-text-${entry.seq}-${i}`,
            kind: "agent_message",
            text: block.text,
            timestamp: entry.timestamp,
          });
        } else if (
          block.type === "thinking" &&
          typeof block.thinking === "string"
        ) {
          items.push({
            id: `claude-think-${entry.seq}-${i}`,
            kind: "reasoning",
            text: block.thinking,
            timestamp: entry.timestamp,
          });
        } else if (block.type === "tool_use") {
          items.push({
            id: `claude-tool-${entry.seq}-${i}`,
            kind: "tool",
            title: typeof block.name === "string" ? block.name : "tool_use",
            output: block.input ? JSON.stringify(block.input, null, 2) : "",
            status: "completed",
            timestamp: entry.timestamp,
          });
        }
      }
      continue;
    }

    if (evType === "result" && typeof obj.result === "string") {
      items.push({
        id: `claude-res-${entry.seq}`,
        kind: "agent_message",
        text: obj.result,
        timestamp: entry.timestamp,
      });
      continue;
    }

    // Generic fallback for other JSONL events
    items.push({
      id: `json-${entry.seq}`,
      kind: "raw",
      text: entry.text,
      timestamp: entry.timestamp,
    });
  }

  return items;
}

function CommandCard({ item }: { item: ParsedActivityItem }) {
  const [expanded, setExpanded] = useState(item.status === "failed");
  const hasOutput = Boolean(item.output && item.output.trim() !== "");

  return (
    <div className="rounded-lg border border-[#26262A] bg-[#0E0E10] text-xs">
      <div
        className={`flex items-center justify-between gap-2 px-3 py-2 ${
          hasOutput ? "cursor-pointer hover:bg-[#17171B]" : ""
        }`}
        onClick={() => {
          if (hasOutput) setExpanded((v) => !v);
        }}
      >
        <div className="flex min-w-0 items-center gap-2">
          {item.status === "in_progress" ? (
            <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-[#60A5FA]" />
          ) : item.status === "failed" ? (
            <XCircle className="h-3.5 w-3.5 shrink-0 text-[#F87171]" />
          ) : (
            <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-[#4ADE80]" />
          )}
          <code className="truncate font-mono text-[11px] text-[#EDEDED]">
            $ {item.command}
          </code>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {item.exitCode !== null && item.exitCode !== undefined && (
            <span
              className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
                item.exitCode === 0
                  ? "bg-[#4ADE80]/15 text-[#4ADE80]"
                  : "bg-[#F87171]/15 text-[#F87171]"
              }`}
            >
              exit {item.exitCode}
            </span>
          )}
          {hasOutput &&
            (expanded ? (
              <ChevronDown className="h-3.5 w-3.5 text-[#71717A]" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5 text-[#71717A]" />
            ))}
        </div>
      </div>
      {expanded && hasOutput && (
        <pre className="max-h-56 overflow-auto border-t border-[#26262A] bg-[#09090B] p-2.5 font-mono text-[11px] leading-relaxed text-[#A1A1AA] whitespace-pre-wrap">
          {item.output}
        </pre>
      )}
    </div>
  );
}

export function LiveAgentDrawer({
  runId,
  issueTitle,
  onClose,
}: LiveAgentDrawerProps) {
  const { status, snapshot, entries, error } = useLiveLogStream({
    runId,
    enabled: true,
  });
  const [viewMode, setViewMode] = useState<"activity" | "raw">("activity");
  const [autoScroll, setAutoScroll] = useState(true);
  const scrollContainerRef = useRef<HTMLDivElement | null>(null);

  const activityItems = useMemo(
    () => parseLiveEntriesToActivity(entries),
    [entries]
  );

  useEffect(() => {
    if (!autoScroll) return;
    const el = scrollContainerRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [entries.length, viewMode, autoScroll]);

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-black/60 backdrop-blur-[1px]"
      onClick={onClose}
    >
      <div
        className="flex h-full w-full max-w-3xl flex-col border-l border-[#26262A] bg-[#131316] shadow-2xl"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Header */}
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[#26262A] px-5 py-3.5">
          <div className="min-w-0">
            <div className="flex items-center gap-2.5">
              <span className="inline-flex items-center gap-1.5 rounded-full border border-[#26262A] bg-[#0E0E10] px-2.5 py-0.5 font-mono text-[11px] font-medium">
                {snapshot?.active ? (
                  <>
                    <span className="h-2 w-2 animate-pulse rounded-full bg-[#4ADE80]" />
                    <span className="text-[#4ADE80]">LIVE</span>
                  </>
                ) : status === "connected" ? (
                  <>
                    <span className="h-2 w-2 rounded-full bg-[#A1A1AA]" />
                    <span className="text-[#A1A1AA]">IDLE</span>
                  </>
                ) : (
                  <>
                    <span className="h-2 w-2 animate-pulse rounded-full bg-[#FBBF24]" />
                    <span className="text-[#FBBF24]">{status.toUpperCase()}</span>
                  </>
                )}
              </span>
              <h2 className="truncate font-mono text-xs font-semibold text-[#EDEDED]">
                {runId}
              </h2>
              {snapshot?.step_name && (
                <span className="rounded bg-[#26262A] px-2 py-0.5 font-mono text-[11px] text-[#EDEDED]">
                  {snapshot.step_name}
                </span>
              )}
              {(snapshot?.harness || snapshot?.model) && (
                <span className="hidden font-mono text-[11px] text-[#71717A] sm:inline">
                  {[snapshot.harness, snapshot.model].filter(Boolean).join(" · ")}
                </span>
              )}
            </div>
            {issueTitle && (
              <p className="mt-1 truncate text-xs text-[#A1A1AA]">
                {issueTitle}
              </p>
            )}
          </div>

          <div className="flex items-center gap-2">
            <div className="inline-flex rounded-lg border border-[#26262A] bg-[#0E0E10] p-0.5">
              <button
                type="button"
                onClick={() => setViewMode("activity")}
                className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-mono text-[11px] transition-colors ${
                  viewMode === "activity"
                    ? "bg-[#26262A] text-[#EDEDED]"
                    : "text-[#71717A] hover:text-[#A1A1AA]"
                }`}
              >
                <Activity className="h-3 w-3" />
                <span>Activity</span>
              </button>
              <button
                type="button"
                onClick={() => setViewMode("raw")}
                className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-mono text-[11px] transition-colors ${
                  viewMode === "raw"
                    ? "bg-[#26262A] text-[#EDEDED]"
                    : "text-[#71717A] hover:text-[#A1A1AA]"
                }`}
              >
                <Terminal className="h-3 w-3" />
                <span>Raw</span>
              </button>
            </div>

            <button
              type="button"
              onClick={() => setAutoScroll((v) => !v)}
              className={`rounded-lg border px-2.5 py-1 font-mono text-[11px] transition-colors ${
                autoScroll
                  ? "border-[#4ADE80]/40 bg-[#4ADE80]/10 text-[#4ADE80]"
                  : "border-[#26262A] bg-[#0E0E10] text-[#71717A] hover:text-[#EDEDED]"
              }`}
            >
              Auto-scroll
            </button>

            <button
              type="button"
              onClick={onClose}
              aria-label="Close live stream"
              className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-1.5 text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {/* Body */}
        <div
          ref={scrollContainerRef}
          className="flex-1 space-y-2.5 overflow-y-auto p-5"
        >
          {error && (
            <div className="rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 font-mono text-xs text-[#F87171]">
              {error}
            </div>
          )}

          {entries.length === 0 ? (
            <div className="flex h-full min-h-[240px] flex-col items-center justify-center gap-2 text-center">
              <Loader2 className="h-5 w-5 animate-spin text-[#71717A]" />
              <p className="text-sm text-[#A1A1AA]">
                {snapshot?.active
                  ? "Connected. Waiting for the agent to emit output..."
                  : "No active live output buffered for this run right now."}
              </p>
              <p className="max-w-md text-xs text-[#71717A]">
                Output streams here line-by-line as soon as the sandboxed agent
                starts emitting messages or running commands. Completed steps
                are also saved as Raw Output artifacts.
              </p>
            </div>
          ) : viewMode === "raw" ? (
            <div className="space-y-1 font-mono text-[11px] leading-relaxed">
              {entries.map((entry) => (
                <div
                  key={entry.seq}
                  className={`flex gap-2 rounded px-2 py-0.5 ${
                    entry.stream === "stderr"
                      ? "bg-[#FBBF24]/5 text-[#FBBF24]"
                      : entry.stream === "system"
                        ? "text-[#71717A]"
                        : "text-[#EDEDED]"
                  }`}
                >
                  <span className="shrink-0 select-none text-[#52525B]">
                    {entry.stream === "stderr"
                      ? "[ERR]"
                      : entry.stream === "system"
                        ? "[SYS]"
                        : "[OUT]"}
                  </span>
                  <span className="break-all whitespace-pre-wrap">
                    {entry.text}
                  </span>
                </div>
              ))}
            </div>
          ) : (
            <div className="space-y-2.5">
              {activityItems.map((item) => {
                if (item.kind === "system") {
                  return (
                    <div
                      key={item.id}
                      className="flex items-center gap-2 py-0.5 font-mono text-[11px] text-[#71717A]"
                    >
                      <span className="h-px flex-1 bg-[#26262A]" />
                      <span>{item.text}</span>
                      <span className="h-px flex-1 bg-[#26262A]" />
                    </div>
                  );
                }
                if (item.kind === "agent_message") {
                  return (
                    <div
                      key={item.id}
                      className="rounded-lg border border-[#3B82F6]/30 bg-[#3B82F6]/5 p-3"
                    >
                      <div className="mb-1 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wide text-[#60A5FA]">
                        <Bot className="h-3.5 w-3.5" />
                        <span>Agent</span>
                      </div>
                      <div className="whitespace-pre-wrap text-xs leading-relaxed text-[#EDEDED]">
                        {item.text}
                      </div>
                    </div>
                  );
                }
                if (item.kind === "reasoning") {
                  return (
                    <div
                      key={item.id}
                      className="rounded-lg border border-[#26262A] bg-[#0E0E10]/70 px-3 py-2"
                    >
                      <div className="mb-1 flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wide text-[#71717A]">
                        <Cpu className="h-3 w-3" />
                        <span>Thinking</span>
                      </div>
                      <div className="whitespace-pre-wrap text-xs leading-relaxed text-[#A1A1AA]">
                        {item.text}
                      </div>
                    </div>
                  );
                }
                if (item.kind === "command") {
                  return <CommandCard key={item.id} item={item} />;
                }
                if (item.kind === "tool") {
                  return (
                    <div
                      key={item.id}
                      className="rounded-lg border border-[#26262A] bg-[#0E0E10] p-2.5 text-xs"
                    >
                      <div className="font-mono text-[11px] font-medium text-[#A1A1AA]">
                        Tool: {item.title}
                      </div>
                      {item.output && (
                        <pre className="mt-1.5 max-h-40 overflow-auto font-mono text-[11px] text-[#71717A] whitespace-pre-wrap">
                          {item.output}
                        </pre>
                      )}
                    </div>
                  );
                }
                if (item.kind === "usage" && item.usage) {
                  return (
                    <div
                      key={item.id}
                      className="flex flex-wrap items-center gap-3 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-1.5 font-mono text-[11px] text-[#A1A1AA]"
                    >
                      <span className="text-[#71717A]">Turn usage:</span>
                      {item.usage.input !== undefined && (
                        <span>{formatTokenCount(item.usage.input)} in</span>
                      )}
                      {item.usage.cached !== undefined && (
                        <span>{formatTokenCount(item.usage.cached)} cached</span>
                      )}
                      {item.usage.output !== undefined && (
                        <span>{formatTokenCount(item.usage.output)} out</span>
                      )}
                    </div>
                  );
                }
                if (item.kind === "stderr") {
                  return (
                    <pre
                      key={item.id}
                      className="rounded border border-[#FBBF24]/25 bg-[#FBBF24]/5 px-2.5 py-1.5 font-mono text-[11px] text-[#FBBF24] whitespace-pre-wrap"
                    >
                      {item.text}
                    </pre>
                  );
                }
                return (
                  <pre
                    key={item.id}
                    className="rounded border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 font-mono text-[11px] text-[#A1A1AA] whitespace-pre-wrap"
                  >
                    {item.text}
                  </pre>
                );
              })}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
