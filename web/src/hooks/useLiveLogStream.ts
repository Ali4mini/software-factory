import { useEffect, useRef, useState } from "react";
import {
  LiveLogEntry,
  LiveLogSnapshot,
  getOperatorToken,
} from "../api/client";
import { EventStreamStatus } from "./useEventStream";

export interface UseLiveLogStreamOptions {
  runId: string;
  enabled?: boolean;
  maxEntries?: number;
}

export interface UseLiveLogStreamResult {
  status: EventStreamStatus;
  snapshot: LiveLogSnapshot | null;
  entries: LiveLogEntry[];
  error: string | null;
}

const DEFAULT_MAX_ENTRIES = 1500;
const INITIAL_BACKOFF_MS = 500;
const MAX_BACKOFF_MS = 10000;

export function useLiveLogStream({
  runId,
  enabled = true,
  maxEntries = DEFAULT_MAX_ENTRIES,
}: UseLiveLogStreamOptions): UseLiveLogStreamResult {
  const [status, setStatus] = useState<EventStreamStatus>(
    enabled ? "connecting" : "disconnected"
  );
  const [snapshot, setSnapshot] = useState<LiveLogSnapshot | null>(null);
  const [entries, setEntries] = useState<LiveLogEntry[]>([]);
  const [error, setError] = useState<string | null>(null);

  const lastSeqRef = useRef<number>(0);

  useEffect(() => {
    if (!enabled || !runId) {
      setStatus("disconnected");
      return;
    }

    lastSeqRef.current = 0;
    setSnapshot(null);
    setEntries([]);
    setError(null);

    let cancelled = false;
    let attempt = 0;
    let reconnectTimer: number | null = null;
    let activeController: AbortController | null = null;

    const appendEntries = (incoming: LiveLogEntry[]) => {
      if (incoming.length === 0) return;
      setEntries((prev) => {
        const seen = new Set(prev.map((e) => e.seq));
        const next = [...prev];
        for (const item of incoming) {
          if (seen.has(item.seq)) continue;
          seen.add(item.seq);
          next.push(item);
          if (item.seq > lastSeqRef.current) {
            lastSeqRef.current = item.seq;
          }
        }
        if (next.length > maxEntries) {
          return next.slice(next.length - maxEntries);
        }
        return next;
      });
    };

    const connect = async () => {
      if (cancelled) return;
      setStatus(attempt === 0 ? "connecting" : "reconnecting");

      activeController = new AbortController();
      const params = new URLSearchParams();
      if (lastSeqRef.current > 0) {
        params.set("after_seq", String(lastSeqRef.current));
      }
      const qs = params.toString();
      const url = `/api/v1/runs/${encodeURIComponent(runId)}/live${qs ? `?${qs}` : ""}`;

      const headers = new Headers();
      headers.set("Accept", "text/event-stream");
      const token = getOperatorToken();
      if (token) {
        headers.set("Authorization", `Bearer ${token}`);
      }

      try {
        const res = await fetch(url, {
          method: "GET",
          headers,
          credentials: "include",
          signal: activeController.signal,
        });

        if (!res.ok) {
          throw new Error(`Live stream failed (HTTP ${res.status})`);
        }
        if (!res.body) {
          throw new Error("Live stream response body unavailable");
        }

        attempt = 0;
        setStatus("connected");
        setError(null);

        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";

        while (!cancelled) {
          const { value, done } = await reader.read();
          if (done) {
            break;
          }
          buffer += decoder.decode(value, { stream: true });
          const blocks = buffer.split(/\r?\n\r?\n/);
          buffer = blocks.pop() ?? "";

          for (const block of blocks) {
            if (!block.trim()) continue;
            let eventName = "message";
            const dataLines: string[] = [];
            for (const line of block.split(/\r?\n/)) {
              if (!line || line.startsWith(":")) continue;
              const colon = line.indexOf(":");
              const field = colon === -1 ? line : line.slice(0, colon);
              let val = colon === -1 ? "" : line.slice(colon + 1);
              if (val.startsWith(" ")) val = val.slice(1);
              if (field === "event") eventName = val;
              else if (field === "data") dataLines.push(val);
            }
            if (dataLines.length === 0) continue;
            const rawData = dataLines.join("\n");
            try {
              if (eventName === "snapshot") {
                const snap = JSON.parse(rawData) as LiveLogSnapshot;
                setSnapshot(snap);
                if (Array.isArray(snap.entries) && snap.entries.length > 0) {
                  appendEntries(snap.entries);
                }
              } else if (eventName === "log") {
                const entry = JSON.parse(rawData) as LiveLogEntry;
                if (entry.stream === "system" && entry.text.startsWith("Started step:")) {
                  setSnapshot((prev) => ({
                    run_id: runId,
                    step_id: entry.step_id,
                    step_name: entry.step_name,
                    harness: prev?.harness,
                    model: prev?.model,
                    active: true,
                    entries: [],
                  }));
                  setEntries([entry]);
                  lastSeqRef.current = entry.seq;
                } else {
                  if (entry.stream === "system" && entry.text.startsWith("Step finished")) {
                    setSnapshot((prev) =>
                      prev ? { ...prev, active: false } : prev
                    );
                  }
                  appendEntries([entry]);
                }
              }
            } catch {
              // Ignore malformed SSE payload
            }
          }
        }
      } catch (err) {
        if (cancelled || (err instanceof DOMException && err.name === "AbortError")) {
          return;
        }
        setError(err instanceof Error ? err.message : "Live stream disconnected");
      }

      if (!cancelled) {
        attempt += 1;
        setStatus("reconnecting");
        const delay = Math.min(
          INITIAL_BACKOFF_MS * Math.pow(2, Math.min(attempt - 1, 5)),
          MAX_BACKOFF_MS
        );
        reconnectTimer = window.setTimeout(() => {
          void connect();
        }, delay);
      }
    };

    void connect();

    return () => {
      cancelled = true;
      if (reconnectTimer !== null) {
        window.clearTimeout(reconnectTimer);
      }
      if (activeController) {
        activeController.abort();
      }
    };
  }, [runId, enabled, maxEntries]);

  return { status, snapshot, entries, error };
}
