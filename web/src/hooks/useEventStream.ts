import { useCallback, useEffect, useRef, useState } from "react";
import { FactoryEvent, getOperatorToken } from "../api/client";

export type EventStreamStatus =
  | "connecting"
  | "connected"
  | "reconnecting"
  | "disconnected";

export interface UseEventStreamOptions {
  url?: string;
  runId?: string;
  token?: string | null;
  enabled?: boolean;
  initialBackoffMs?: number;
  maxBackoffMs?: number;
  maxEvents?: number;
  fetchImpl?: typeof fetch;
  onEvent?: (event: FactoryEvent) => void;
  onResync?: () => void | Promise<void>;
  onUnauthorized?: () => void;
}

export interface UseEventStreamResult {
  status: EventStreamStatus;
  events: FactoryEvent[];
  lastEventId: number | null;
  error: string | null;
  reconnectAttempt: number;
  clearEvents: () => void;
}

const DEFAULT_SSE_URL = "/api/v1/events/stream";
const DEFAULT_INITIAL_BACKOFF_MS = 500;
const DEFAULT_MAX_BACKOFF_MS = 15000;
const DEFAULT_MAX_EVENTS = 500;

interface ParsedSSEFrame {
  id?: string;
  event?: string;
  data: string;
}

function parseSSEBlock(block: string): ParsedSSEFrame | null {
  const lines = block.split(/\r?\n/);
  let id: string | undefined;
  let event: string | undefined;
  const dataLines: string[] = [];

  for (const line of lines) {
    if (line === "" || line.startsWith(":")) {
      continue;
    }
    const colonIdx = line.indexOf(":");
    const field = colonIdx === -1 ? line : line.slice(0, colonIdx);
    let value = colonIdx === -1 ? "" : line.slice(colonIdx + 1);
    if (value.startsWith(" ")) {
      value = value.slice(1);
    }

    switch (field) {
      case "id":
        id = value;
        break;
      case "event":
        event = value;
        break;
      case "data":
        dataLines.push(value);
        break;
      default:
        break;
    }
  }

  if (dataLines.length === 0 && id === undefined && event === undefined) {
    return null;
  }

  return {
    id,
    event,
    data: dataLines.join("\n"),
  };
}

function toFactoryEvent(frame: ParsedSSEFrame): FactoryEvent | null {
  if (!frame.data) {
    return null;
  }
  try {
    const parsed = JSON.parse(frame.data) as Partial<FactoryEvent>;
    const numericId =
      typeof parsed.id === "number"
        ? parsed.id
        : frame.id !== undefined && /^\d+$/.test(frame.id)
          ? Number.parseInt(frame.id, 10)
          : 0;
    return {
      id: numericId,
      run_id: parsed.run_id,
      step_id: parsed.step_id,
      event_type: parsed.event_type || frame.event || "message",
      actor_type: parsed.actor_type || "system",
      actor_id: parsed.actor_id || "unknown",
      payload_json: parsed.payload_json ?? "{}",
      created_at: parsed.created_at || new Date().toISOString(),
    };
  } catch {
    const numericId =
      frame.id !== undefined && /^\d+$/.test(frame.id)
        ? Number.parseInt(frame.id, 10)
        : 0;
    return {
      id: numericId,
      event_type: frame.event || "message",
      actor_type: "system",
      actor_id: "stream",
      payload_json: frame.data,
      created_at: new Date().toISOString(),
    };
  }
}

export function useEventStream(
  options: UseEventStreamOptions = {}
): UseEventStreamResult {
  const {
    url = DEFAULT_SSE_URL,
    runId,
    token,
    enabled = true,
    initialBackoffMs = DEFAULT_INITIAL_BACKOFF_MS,
    maxBackoffMs = DEFAULT_MAX_BACKOFF_MS,
    maxEvents = DEFAULT_MAX_EVENTS,
    fetchImpl,
    onEvent,
    onResync,
    onUnauthorized,
  } = options;

  const [status, setStatus] = useState<EventStreamStatus>(
    enabled ? "connecting" : "disconnected"
  );
  const [events, setEvents] = useState<FactoryEvent[]>([]);
  const [lastEventId, setLastEventId] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [reconnectAttempt, setReconnectAttempt] = useState(0);

  const streamKey = `${url}::${runId ?? ""}`;
  const prevStreamKeyRef = useRef<string>(streamKey);
  const lastEventIdRef = useRef<number | null>(null);
  const onEventRef = useRef(onEvent);
  const onResyncRef = useRef(onResync);
  const onUnauthorizedRef = useRef(onUnauthorized);

  onEventRef.current = onEvent;
  onResyncRef.current = onResync;
  onUnauthorizedRef.current = onUnauthorized;

  const clearEvents = useCallback(() => {
    setEvents([]);
  }, []);

  useEffect(() => {
    if (prevStreamKeyRef.current !== streamKey) {
      prevStreamKeyRef.current = streamKey;
      lastEventIdRef.current = null;
      setLastEventId(null);
      setEvents([]);
    }

    if (!enabled) {
      setStatus("disconnected");
      return;
    }

    let disposed = false;
    let activeController: AbortController | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    let attempt = 0;
    let needsResync = false;

    const clearPendingTimer = () => {
      if (retryTimer !== null) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }
    };

    const targetURL = (() => {
      if (!runId) {
        return url;
      }
      const sep = url.includes("?") ? "&" : "?";
      return `${url}${sep}run_id=${encodeURIComponent(runId)}`;
    })();

    const scheduleReconnect = (errMessage: string) => {
      if (disposed) {
        return;
      }
      needsResync = true;
      const delay = Math.min(maxBackoffMs, initialBackoffMs * 2 ** attempt);
      attempt += 1;
      setReconnectAttempt(attempt);
      setStatus("reconnecting");
      setError(errMessage);
      clearPendingTimer();
      retryTimer = setTimeout(() => {
        if (!disposed) {
          void connect();
        }
      }, delay);
    };

    const handleFrame = (frame: ParsedSSEFrame) => {
      if (frame.id !== undefined && /^\d+$/.test(frame.id)) {
        const parsedId = Number.parseInt(frame.id, 10);
        lastEventIdRef.current = parsedId;
        setLastEventId(parsedId);
      }

      const ev = toFactoryEvent(frame);
      if (!ev) {
        return;
      }
      if (ev.id > 0) {
        lastEventIdRef.current = ev.id;
        setLastEventId(ev.id);
      }

      setEvents((prev) => {
        if (ev.id > 0 && prev.some((item) => item.id === ev.id)) {
          return prev;
        }
        const next = [...prev, ev];
        return next.length > maxEvents ? next.slice(next.length - maxEvents) : next;
      });
      onEventRef.current?.(ev);
    };

    const connect = async () => {
      if (disposed) {
        return;
      }

      activeController?.abort();
      const controller = new AbortController();
      activeController = controller;

      setStatus(attempt > 0 ? "reconnecting" : "connecting");

      const fetchFn = fetchImpl ?? globalThis.fetch;
      const headers: Record<string, string> = {
        Accept: "text/event-stream",
      };

      const resolvedToken =
        token !== undefined ? token?.trim() || null : getOperatorToken();
      if (resolvedToken) {
        headers["Authorization"] = `Bearer ${resolvedToken}`;
      }
      if (lastEventIdRef.current !== null) {
        headers["Last-Event-ID"] = String(lastEventIdRef.current);
      }

      try {
        const response = await fetchFn(targetURL, {
          method: "GET",
          headers,
          credentials: "include",
          signal: controller.signal,
        });

        if (disposed || controller.signal.aborted) {
          return;
        }

        if (!response.ok) {
          if (response.status === 401 || response.status === 403) {
            clearPendingTimer();
            setStatus("disconnected");
            setReconnectAttempt(0);
            setError(`SSE stream unauthorized (HTTP ${response.status})`);
            onUnauthorizedRef.current?.();
            return;
          }
          scheduleReconnect(`SSE connection failed with HTTP ${response.status}`);
          return;
        }

        if (!response.body) {
          scheduleReconnect("SSE stream missing readable body");
          return;
        }

        const shouldResync = needsResync;
        attempt = 0;
        needsResync = true;
        setReconnectAttempt(0);
        setStatus("connected");
        setError(null);

        if (shouldResync) {
          void Promise.resolve(onResyncRef.current?.()).catch(() => {
            // Resync callback errors are surfaced by the caller's fetch handler.
          });
        }

        const reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";

        while (!disposed && !controller.signal.aborted) {
          const { done, value } = await reader.read();
          if (disposed || controller.signal.aborted || done) {
            break;
          }
          buffer += decoder.decode(value, { stream: true });

          const normalized = buffer.replace(/\r\n/g, "\n");
          const blocks = normalized.split("\n\n");
          buffer = blocks.pop() ?? "";

          for (const block of blocks) {
            const frame = parseSSEBlock(block);
            if (frame) {
              handleFrame(frame);
            }
          }
        }

        if (!disposed && !controller.signal.aborted) {
          scheduleReconnect("SSE stream closed by server");
        }
      } catch (err) {
        if (disposed || controller.signal.aborted) {
          return;
        }
        const msg = err instanceof Error ? err.message : "SSE stream disconnected";
        scheduleReconnect(msg);
      }
    };

    void connect();

    return () => {
      disposed = true;
      clearPendingTimer();
      activeController?.abort();
    };
  }, [
    url,
    runId,
    token,
    enabled,
    initialBackoffMs,
    maxBackoffMs,
    maxEvents,
    fetchImpl,
  ]);

  return {
    status,
    events,
    lastEventId,
    error,
    reconnectAttempt,
    clearEvents,
  };
}
