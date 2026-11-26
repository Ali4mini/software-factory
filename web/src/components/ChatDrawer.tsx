import {
  KeyboardEvent,
  ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import {
  ArrowUpRight,
  Bot,
  MessageSquare,
  Plus,
  Send,
  Sparkles,
  Square,
  Trash2,
  X,
} from "lucide-react";
import {
  APIError,
  ChatCitation,
  ChatMessage,
  ChatSession,
  createChatSession,
  deleteChatSession,
  getChatSessionMessages,
  listChatSessions,
  sendChatMessage,
} from "../api/client";

export interface ChatDrawerProps {
  open: boolean;
  onClose: () => void;
  onSelectRun: (runId: string) => void;
  actorId?: string | null;
}

const STARTER_PROMPTS = [
  "Why did the last run fail?",
  "Which runs are waiting for human review?",
  "What is our current queue & capacity status?",
  "Summarize spend and token usage this week",
];

function resolveCitationRunId(citation: ChatCitation): string | null {
  if (citation.run_id && citation.run_id.trim() !== "") {
    return citation.run_id.trim();
  }
  if (citation.kind === "run" && citation.id.trim() !== "") {
    return citation.id.trim();
  }
  return null;
}

function renderMessageContent(
  content: string,
  onSelectRun: (runId: string) => void
): ReactNode {
  // Convert bare #/runs/<id> tokens (not already inside markdown links) into markdown links.
  const normalized = content.replace(
    /(^|[\s(])(#\/runs\/([A-Za-z0-9._-]+))/g,
    "$1[$2]($2)"
  );

  return (
    <div className="space-y-2 text-[13px] leading-relaxed">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          a: ({ href, children }) => {
            const runMatch = href?.match(/^#\/runs\/([A-Za-z0-9._-]+)$/);
            if (runMatch) {
              const runId = runMatch[1];
              return (
                <a
                  href={href}
                  onClick={(e) => {
                    e.preventDefault();
                    onSelectRun(runId);
                  }}
                  className="inline-flex items-center gap-0.5 rounded bg-[#B4F224]/15 px-1.5 py-0.5 font-mono text-[11px] font-medium text-[#B4F224] underline decoration-[#B4F224]/45 underline-offset-2 transition-colors hover:bg-[#B4F224]/25"
                >
                  <span>{children}</span>
                  <ArrowUpRight className="h-3 w-3 shrink-0" />
                </a>
              );
            }
            return (
              <a
                href={href}
                target="_blank"
                rel="noopener noreferrer"
                className="text-[#B4F224] underline decoration-[#B4F224]/45 underline-offset-2 hover:text-[#c8f75a]"
              >
                {children}
              </a>
            );
          },
          p: ({ children }) => <p className="my-1.5 first:mt-0 last:mb-0">{children}</p>,
          ul: ({ children }) => (
            <ul className="my-1.5 list-disc space-y-1 pl-5 first:mt-0 last:mb-0">{children}</ul>
          ),
          ol: ({ children }) => (
            <ol className="my-1.5 list-decimal space-y-1 pl-5 first:mt-0 last:mb-0">{children}</ol>
          ),
          li: ({ children }) => <li className="leading-relaxed">{children}</li>,
          h1: ({ children }) => (
            <h1 className="mt-3 mb-1.5 text-sm font-semibold text-[#EDEDED] first:mt-0">{children}</h1>
          ),
          h2: ({ children }) => (
            <h2 className="mt-2.5 mb-1 text-[13px] font-semibold text-[#EDEDED] first:mt-0">{children}</h2>
          ),
          h3: ({ children }) => (
            <h3 className="mt-2 mb-1 text-xs font-semibold text-[#EDEDED] first:mt-0">{children}</h3>
          ),
          blockquote: ({ children }) => (
            <blockquote className="my-2 border-l-2 border-[#B4F224]/40 pl-3 text-[#A1A1AA]">
              {children}
            </blockquote>
          ),
          code: ({ className, children, ...props }) => {
            const isBlock = Boolean(className?.includes("language-"));
            if (isBlock) {
              return (
                <code className={`font-mono text-[12px] text-[#EDEDED] ${className ?? ""}`} {...props}>
                  {children}
                </code>
              );
            }
            return (
              <code
                className="rounded bg-[#0A0A0B] px-1.5 py-0.5 font-mono text-[11.5px] text-[#E4E4E7]"
                {...props}
              >
                {children}
              </code>
            );
          },
          pre: ({ children }) => (
            <pre className="my-2 overflow-x-auto rounded-lg border border-[#26262A] bg-[#0A0A0B] p-2.5 font-mono text-[12px] leading-snug">
              {children}
            </pre>
          ),
          table: ({ children }) => (
            <div className="my-2 overflow-x-auto rounded-lg border border-[#26262A]">
              <table className="w-full border-collapse text-left text-xs">{children}</table>
            </div>
          ),
          th: ({ children }) => (
            <th className="border-b border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 font-mono text-[11px] font-semibold text-[#A1A1AA]">
              {children}
            </th>
          ),
          td: ({ children }) => (
            <td className="border-b border-[#26262A]/60 px-2.5 py-1.5 text-[#EDEDED]">{children}</td>
          ),
          hr: () => <hr className="my-2.5 border-[#26262A]" />,
        }}
      >
        {normalized}
      </ReactMarkdown>
    </div>
  );
}

function deriveSessionTitle(prompt: string): string {
  const clean = prompt.replace(/\s+/g, " ").trim();
  if (clean.length <= 48) {
    return clean;
  }
  return `${clean.slice(0, 45)}...`;
}

export function ChatDrawer({
  open,
  onClose,
  onSelectRun,
  actorId = null,
}: ChatDrawerProps) {
  const [sessions, setSessions] = useState<ChatSession[]>([]);
  const [activeSessionId, setActiveSessionId] = useState<string | null>(null);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [draft, setDraft] = useState("");

  const [loadingSessions, setLoadingSessions] = useState(false);
  const [loadingMessages, setLoadingMessages] = useState(false);
  const [streaming, setStreaming] = useState(false);
  const [streamingText, setStreamingText] = useState("");
  const [deletingSession, setDeletingSession] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const messagesEndRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  const initializedRef = useRef(false);
  const loadFailedRef = useRef(false);
  const prevActorIdRef = useRef<string | null | undefined>(actorId);

  const loadSessionMessages = useCallback(async (sessionId: string) => {
    setLoadingMessages(true);
    setError(null);
    try {
      const detail = await getChatSessionMessages(sessionId);
      setMessages(detail.messages ?? []);
    } catch (err) {
      setError(
        err instanceof APIError
          ? err.message
          : "Failed to load conversation messages"
      );
    } finally {
      setLoadingMessages(false);
    }
  }, []);

  const refreshSessions = useCallback(
    async (selectFirstIfNone = false) => {
      setLoadingSessions(true);
      try {
        const res = await listChatSessions();
        const list = res.sessions ?? [];
        loadFailedRef.current = false;
        setError(null);
        setSessions(list);
        if (selectFirstIfNone && list.length > 0) {
          setActiveSessionId(list[0].id);
          await loadSessionMessages(list[0].id);
        }
      } catch (err) {
        loadFailedRef.current = true;
        setError(
          err instanceof APIError
            ? err.message
            : "Failed to load chat sessions"
        );
      } finally {
        setLoadingSessions(false);
      }
    },
    [loadSessionMessages]
  );

  useEffect(() => {
    if (prevActorIdRef.current === actorId) {
      return;
    }
    prevActorIdRef.current = actorId;
    if (abortRef.current) {
      abortRef.current.abort();
      abortRef.current = null;
    }
    setSessions([]);
    setActiveSessionId(null);
    setMessages([]);
    setDraft("");
    setStreaming(false);
    setStreamingText("");
    setError(null);
    initializedRef.current = false;
    loadFailedRef.current = false;
    if (open && actorId) {
      initializedRef.current = true;
      void refreshSessions(true);
    }
  }, [actorId, open, refreshSessions]);

  useEffect(() => {
    if (!open) {
      return;
    }
    if (!initializedRef.current || loadFailedRef.current) {
      initializedRef.current = true;
      void refreshSessions(true);
    }
    const timer = window.setTimeout(() => {
      inputRef.current?.focus();
    }, 0);
    return () => window.clearTimeout(timer);
  }, [open, refreshSessions]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const handleKeyDown = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [open, onClose]);

  useEffect(() => {
    messagesEndRef.current?.scrollIntoView?.({ behavior: "smooth" });
  }, [messages, streamingText]);

  const handleNewChat = () => {
    if (streaming) {
      abortRef.current?.abort();
      abortRef.current = null;
      setStreaming(false);
      setStreamingText("");
    }
    setActiveSessionId(null);
    setMessages([]);
    setError(null);
    inputRef.current?.focus();
  };

  const handleSelectSession = async (sessionId: string) => {
    if (streaming) {
      abortRef.current?.abort();
      abortRef.current = null;
      setStreaming(false);
      setStreamingText("");
    }
    if (!sessionId) {
      setActiveSessionId(null);
      setMessages([]);
      setError(null);
      return;
    }
    setActiveSessionId(sessionId);
    await loadSessionMessages(sessionId);
  };

  const handleDeleteCurrentSession = async () => {
    if (!activeSessionId || deletingSession || streaming) {
      return;
    }
    const targetId = activeSessionId;
    setDeletingSession(true);
    setError(null);
    try {
      await deleteChatSession(targetId);
      const remaining = sessions.filter((s) => s.id !== targetId);
      setSessions(remaining);
      if (remaining.length > 0) {
        setActiveSessionId(remaining[0].id);
        await loadSessionMessages(remaining[0].id);
      } else {
        setActiveSessionId(null);
        setMessages([]);
      }
    } catch (err) {
      setError(
        err instanceof APIError
          ? err.message
          : "Failed to delete chat session"
      );
    } finally {
      setDeletingSession(false);
    }
  };

  const handleStopStreaming = () => {
    abortRef.current?.abort();
    abortRef.current = null;
    setStreaming(false);
  };

  const submitPrompt = useCallback(
    async (rawText: string) => {
      const content = rawText.trim();
      if (!content || streaming) {
        return;
      }

      setError(null);
      setDraft("");
      setStreaming(true);
      setStreamingText("");

      const controller = new AbortController();
      abortRef.current = controller;

      const optimisticId = -Date.now();
      const optimisticUserMsg: ChatMessage = {
        id: optimisticId,
        session_id: activeSessionId ?? "pending",
        role: "user",
        content,
        citations: [],
        tokens_in: 0,
        tokens_out: 0,
        created_at: new Date().toISOString(),
      };
      setMessages((prev) => [...prev, optimisticUserMsg]);

      try {
        let sessionId = activeSessionId;
        if (!sessionId) {
          const created = await createChatSession(deriveSessionTitle(content));
          sessionId = created.id;
          setActiveSessionId(created.id);
          setSessions((prev) => [
            created,
            ...prev.filter((s) => s.id !== created.id),
          ]);
        }

        let accumulated = "";
        let finalized = false;

        await sendChatMessage(sessionId, content, {
          signal: controller.signal,
          onUserMessage: (persisted) => {
            setMessages((prev) =>
              prev.map((m) => (m.id === optimisticId ? persisted : m))
            );
          },
          onDelta: (chunk) => {
            accumulated += chunk;
            setStreamingText(accumulated);
          },
          onDone: (assistantMsg) => {
            finalized = true;
            setStreamingText("");
            setMessages((prev) => [...prev, assistantMsg]);
          },
          onError: (msg) => {
            setError(msg);
          },
        });

        if (!finalized && accumulated.trim() !== "") {
          setMessages((prev) => [
            ...prev,
            {
              id: -Date.now() - 1,
              session_id: sessionId,
              role: "assistant",
              content: accumulated,
              citations: [],
              tokens_in: 0,
              tokens_out: 0,
              created_at: new Date().toISOString(),
            },
          ]);
          setStreamingText("");
        }
      } catch (err) {
        if (err instanceof DOMException && err.name === "AbortError") {
          setStreamingText("");
          return;
        }
        setError(
          err instanceof APIError
            ? err.message
            : err instanceof Error
              ? err.message
              : "Failed to send message"
        );
      } finally {
        abortRef.current = null;
        setStreaming(false);
        setStreamingText("");
      }
    },
    [activeSessionId, streaming]
  );

  const handleComposerKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void submitPrompt(draft);
    }
  };

  const activeSession = useMemo(
    () => sessions.find((s) => s.id === activeSessionId) ?? null,
    [sessions, activeSessionId]
  );

  if (!open) {
    return null;
  }

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-[#0A0A0B]/70 backdrop-blur-xs"
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          onClose();
        }
      }}
    >
      <aside
        role="dialog"
        aria-modal="true"
        aria-label="Factory Assistant"
        data-testid="chat-drawer"
        className="flex h-full w-full max-w-xl flex-col border-l border-[#26262A] bg-[#0E0E10] text-[#EDEDED] shadow-[0_16px_48px_rgba(0,0,0,0.85)]"
      >
        {/* Drawer Header */}
        <div className="flex items-center justify-between gap-3 border-b border-[#26262A] bg-[#131316] px-4 py-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-[#B4F224]/30 bg-[#B4F224]/10 text-[#B4F224]">
              <Bot className="h-4 w-4" />
            </div>
            <div className="min-w-0">
              <h2 className="truncate text-sm font-semibold tracking-tight text-[#EDEDED]">
                Factory Assistant
              </h2>
              <p className="truncate font-mono text-[11px] text-[#71717A]">
                Runs, failures, capacity & runtime knobs
              </p>
            </div>
          </div>

          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={handleNewChat}
              data-testid="chat-new-session-btn"
              className="inline-flex items-center gap-1 rounded-lg border border-[#26262A] bg-[#0E0E10] px-2.5 py-1.5 text-xs font-medium text-[#EDEDED] transition-colors hover:border-[#3F3F46] hover:bg-[#18181B]"
            >
              <Plus className="h-3.5 w-3.5 text-[#B4F224]" />
              <span>New Chat</span>
            </button>
            <button
              type="button"
              onClick={onClose}
              aria-label="Close Factory Assistant"
              className="rounded-lg p-1.5 text-[#71717A] transition-colors hover:bg-[#18181B] hover:text-[#EDEDED]"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {/* Session Selector Bar */}
        <div className="flex items-center gap-2 border-b border-[#26262A] bg-[#0E0E10] px-4 py-2">
          <MessageSquare className="h-3.5 w-3.5 shrink-0 text-[#71717A]" />
          <select
            aria-label="Chat session"
            data-testid="chat-session-select"
            value={activeSessionId ?? ""}
            disabled={loadingSessions || streaming}
            onChange={(e) => void handleSelectSession(e.target.value)}
            className="min-w-0 flex-1 rounded-md border border-[#26262A] bg-[#131316] px-2.5 py-1 text-xs text-[#EDEDED] focus:border-[#B4F224] focus:outline-none disabled:opacity-60"
          >
            <option value="">
              {sessions.length === 0 ? "New conversation" : "Start new conversation..."}
            </option>
            {sessions.map((s) => (
              <option key={s.id} value={s.id}>
                {s.title || `Session ${s.id.slice(0, 8)}`}
              </option>
            ))}
          </select>

          {activeSession && (
            <button
              type="button"
              onClick={() => void handleDeleteCurrentSession()}
              disabled={deletingSession || streaming}
              aria-label="Delete chat session"
              data-testid="chat-delete-session-btn"
              title="Delete current conversation"
              className="rounded-md border border-[#26262A] bg-[#131316] p-1.5 text-[#71717A] transition-colors hover:border-[#F87171]/40 hover:text-[#F87171] disabled:opacity-40"
            >
              <Trash2 className="h-3.5 w-3.5" />
            </button>
          )}
        </div>

        {/* Messages / Empty State */}
        <div className="flex-1 space-y-3 overflow-y-auto px-4 py-4">
          {error && (
            <div
              role="alert"
              className="rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]"
            >
              {error}
            </div>
          )}

          {loadingMessages ? (
            <div className="py-10 text-center font-mono text-xs text-[#71717A]">
              Loading conversation...
            </div>
          ) : messages.length === 0 && !streaming ? (
            <div className="flex flex-col items-start justify-center space-y-4 py-6">
              <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
                <div className="flex items-center gap-2 text-xs font-semibold text-[#EDEDED]">
                  <Sparkles className="h-3.5 w-3.5 text-[#B4F224]" />
                  <span>Ask the control-plane assistant</span>
                </div>
                <p className="mt-1.5 text-xs leading-relaxed text-[#A1A1AA]">
                  Query live factory runs, step failures, artifacts, host capacity,
                  and runtime knobs with direct citations.
                </p>
              </div>

              <div className="w-full space-y-2">
                <p className="font-mono text-[10px] uppercase tracking-wider text-[#71717A]">
                  Starter prompts
                </p>
                <div className="flex flex-wrap gap-2">
                  {STARTER_PROMPTS.map((prompt) => (
                    <button
                      key={prompt}
                      type="button"
                      onClick={() => void submitPrompt(prompt)}
                      className="rounded-lg border border-[#26262A] bg-[#131316] px-3 py-1.5 text-left text-xs text-[#EDEDED] transition-colors hover:border-[#B4F224]/50 hover:bg-[#18181B] hover:text-[#B4F224]"
                    >
                      {prompt}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          ) : (
            <>
              {messages.map((msg) => {
                const isUser = msg.role === "user";
                const citations = msg.citations ?? [];
                return (
                  <div
                    key={msg.id}
                    data-testid={`chat-message-${msg.role}`}
                    className={`flex flex-col ${isUser ? "items-end" : "items-start"}`}
                  >
                    <div
                      className={`max-w-[90%] rounded-xl border px-3.5 py-2.5 text-xs leading-relaxed ${
                        isUser
                          ? "border-[#B4F224]/30 bg-[#B4F224]/10 text-[#EDEDED]"
                          : "border-[#26262A] bg-[#131316] text-[#EDEDED]"
                      }`}
                    >
                      <div className="mb-1 flex items-center gap-2 font-mono text-[10px] uppercase tracking-wider text-[#71717A]">
                        <span className={isUser ? "text-[#B4F224]" : "text-[#A1A1AA]"}>
                          {isUser ? "You" : "Assistant"}
                        </span>
                        {!isUser && msg.model && (
                          <span className="rounded bg-[#0E0E10] px-1.5 py-0.5 text-[10px] text-[#71717A]">
                            {msg.model}
                          </span>
                        )}
                      </div>

                      <div className="break-words">
                        {renderMessageContent(msg.content, onSelectRun)}
                      </div>

                      {!isUser && citations.length > 0 && (
                        <div className="mt-2.5 flex flex-wrap gap-1.5 border-t border-[#26262A] pt-2">
                          {citations.map((citation, idx) => {
                            const runId = resolveCitationRunId(citation);
                            const label =
                              citation.label ||
                              `${citation.kind}:${citation.id}`;
                            if (runId) {
                              return (
                                <a
                                  key={`${citation.kind}-${citation.id}-${idx}`}
                                  href={`#/runs/${encodeURIComponent(runId)}`}
                                  onClick={(e) => {
                                    e.preventDefault();
                                    onSelectRun(runId);
                                  }}
                                  className="inline-flex items-center gap-1 rounded-md border border-[#B4F224]/35 bg-[#B4F224]/10 px-2 py-0.5 font-mono text-[11px] font-medium text-[#B4F224] transition-colors hover:bg-[#B4F224]/20"
                                >
                                  <span>{label}</span>
                                  <ArrowUpRight className="h-3 w-3 shrink-0" />
                                </a>
                              );
                            }
                            return (
                              <span
                                key={`${citation.kind}-${citation.id}-${idx}`}
                                className="inline-flex items-center rounded-md border border-[#26262A] bg-[#0E0E10] px-2 py-0.5 font-mono text-[11px] text-[#A1A1AA]"
                              >
                                {label}
                              </span>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  </div>
                );
              })}

              {streaming && (
                <div
                  data-testid="chat-streaming-message"
                  className="flex flex-col items-start"
                >
                  <div className="max-w-[90%] rounded-xl border border-[#26262A] bg-[#131316] px-3.5 py-2.5 text-xs leading-relaxed text-[#EDEDED]">
                    <div className="mb-1 flex items-center gap-2 font-mono text-[10px] uppercase tracking-wider text-[#A1A1AA]">
                      <span>Assistant</span>
                      <span className="inline-block h-1.5 w-1.5 animate-pulse rounded-full bg-[#B4F224]" />
                    </div>
                    <div className="break-words">
                      {streamingText
                        ? renderMessageContent(streamingText, onSelectRun)
                        : "Thinking..."}
                    </div>
                  </div>
                </div>
              )}
            </>
          )}
          <div ref={messagesEndRef} />
        </div>

        {/* Input Composer */}
        <div className="border-t border-[#26262A] bg-[#131316] p-3">
          <div className="flex items-end gap-2">
            <textarea
              ref={inputRef}
              rows={2}
              value={draft}
              disabled={streaming}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={handleComposerKeyDown}
              placeholder="Ask about runs, failures, knobs, or capacity... (Enter to send, Shift+Enter for newline)"
              aria-label="Chat message input"
              data-testid="chat-input"
              className="max-h-36 min-h-[44px] flex-1 resize-none rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2 text-xs text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none disabled:opacity-60"
            />
            {streaming ? (
              <button
                type="button"
                onClick={handleStopStreaming}
                aria-label="Stop response"
                data-testid="chat-stop-btn"
                className="inline-flex h-10 shrink-0 items-center justify-center gap-1.5 rounded-lg border border-[#F87171]/40 bg-[#F87171]/15 px-3 text-xs font-semibold text-[#F87171] transition-colors hover:bg-[#F87171]/25"
              >
                <Square className="h-3.5 w-3.5" />
                <span>Stop</span>
              </button>
            ) : (
              <button
                type="button"
                onClick={() => void submitPrompt(draft)}
                disabled={draft.trim() === ""}
                aria-label="Send message"
                data-testid="chat-send-btn"
                className="inline-flex h-10 shrink-0 items-center justify-center gap-1.5 rounded-lg bg-[#B4F224] px-3 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-40"
              >
                <Send className="h-3.5 w-3.5" />
                <span>Send</span>
              </button>
            )}
          </div>
        </div>
      </aside>
    </div>
  );
}
