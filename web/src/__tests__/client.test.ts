import { createElement } from "react";
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { act, render, renderHook, screen } from "@testing-library/react";
import App from "../App";
import { extractStepSummary, runStatusBadgeClasses } from "../utils/format";
import {
  APIError,
  FactoryAPIClient,
  answerGate,
  cancelRun,
  fetchCapacity,
  fetchConfig,
  fetchHealth,
  fetchKnobs,
  fetchMe,
  fetchPlugins,
  fetchRetro,
  fetchRunArtifact,
  fetchRunDetail,
  fetchRunEvents,
  fetchRuns,
  fetchWidgets,
  pauseQueue,
  rerunRun,
  resumeQueue,
  setOperatorToken,
  triggerRetro,
  updateKnob,
} from "../api/client";
import { useEventStream } from "../hooks/useEventStream";

function makeSSEStream(chunks: string[], keepOpen = false): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk));
      }
      if (!keepOpen) {
        controller.close();
      }
    },
  });
}

describe("API Client & SSE Hook", () => {
  beforeEach(() => {
    setOperatorToken(null);
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("api client attaches operator token and surfaces structured API errors", async () => {
    const fetchMock = vi.fn<typeof fetch>();

    // 1. Structured JSON error (e.g. 403 Forbidden or 400 Bad Request)
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ error: "forbidden: operator role required" }), {
        status: 403,
        headers: { "Content-Type": "application/json" },
      })
    );

    const client = new FactoryAPIClient({
      baseUrl: "",
      token: "op-secret-token",
      fetchImpl: fetchMock,
    });

    await expect(client.pauseQueue()).rejects.toMatchObject({
      name: "APIError",
      status: 403,
      message: "forbidden: operator role required",
    });

    const [firstUrl, firstInit] = fetchMock.mock.calls[0];
    expect(firstUrl).toBe("/api/v1/queue/pause");
    expect(firstInit?.method).toBe("POST");
    expect(firstInit?.credentials).toBe("include");
    expect((firstInit?.headers as Record<string, string>)["Authorization"]).toBe(
      "Bearer op-secret-token"
    );

    // 2. Verify APIError instanceof and fallback non-JSON error handling
    fetchMock.mockResolvedValueOnce(
      new Response("gateway unavailable", {
        status: 502,
        statusText: "Bad Gateway",
      })
    );
    try {
      await client.fetchHealth();
      expect.unreachable("expected fetchHealth to throw APIError");
    } catch (err) {
      expect(err).toBeInstanceOf(APIError);
      const apiErr = err as APIError;
      expect(apiErr.status).toBe(502);
      expect(apiErr.message).toContain("gateway unavailable");
    }

    // 3. Verify convenience functions & default client token injection + endpoint contracts
    setOperatorToken("alireza-token");

    const okJSON = (payload: unknown) =>
      new Response(JSON.stringify(payload), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });

    const globalFetch = vi.spyOn(globalThis, "fetch");
    globalFetch
      .mockResolvedValueOnce(
        okJSON({ actor_type: "human", actor_id: "alireza", role: "operator" })
      )
      .mockResolvedValueOnce(
        okJSON({ ok: true, status: "ok", sqlite: { ok: true }, plugins: {} })
      )
      .mockResolvedValueOnce(okJSON({ runs: [] }))
      .mockResolvedValueOnce(
        okJSON({ run: { id: "run-1" }, steps: [], artifacts: [] })
      )
      .mockResolvedValueOnce(okJSON({ run_id: "run-1", events: [] }))
      .mockResolvedValueOnce(
        new Response("# Artifact Content", {
          status: 200,
          headers: { "Content-Type": "text/markdown; charset=utf-8" },
        })
      )
      .mockResolvedValueOnce(okJSON({ id: "run-1", status: "cancelled" }))
      .mockResolvedValueOnce(okJSON({ id: "run-1", status: "queued", current_tier: 1 }))
      .mockResolvedValueOnce(okJSON({ id: "run-1", status: "queued" }))
      .mockResolvedValueOnce(okJSON({ paused: true }))
      .mockResolvedValueOnce(okJSON({ paused: false }))
      .mockResolvedValueOnce(
        okJSON({
          project: "demo",
          tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
          active_runs: 0,
          active_run_ids: [],
          queue_paused: false,
          preemption: { admitting: true, preempted: false, load_avg_ratio: 0.2, free_mem_mb: 4096, healthy_streak: 3, checked_at: "2026-11-22T12:00:00Z" },
        })
      )
      .mockResolvedValueOnce(okJSON({ knobs: [] }))
      .mockResolvedValueOnce(
        okJSON({
          key: "concurrency",
          value: 2,
          default: 1,
          min: 1,
          max: 4,
          description: "Max concurrent runs",
          updated_by: "alireza",
        })
      )
      .mockResolvedValueOnce(okJSON({ read_only: true, config: null, lock: null }))
      .mockResolvedValueOnce(okJSON({ plugins: [] }))
      .mockResolvedValueOnce(okJSON({ widgets: [] }))
      .mockResolvedValueOnce(
        okJSON({
          enabled: true,
          scan_cron: "0 2 * * *",
          pr_cron: "0 3 * * 1",
          core_repo: "Ali4mini/software-factory",
          max_prs_per_week: 3,
          prs_used_last_7d: 0,
          cap_remaining: 3,
          actions: [],
          running: false,
        })
      )
      .mockResolvedValueOnce(
        okJSON({
          run_id: "retro-1",
          mode: "scan",
          trigger_actor: "alireza",
          clusters_found: 0,
          weekly_pr_cap: 3,
          weekly_prs_used: 0,
          weekly_prs_remaining: 3,
          prs_opened: 0,
          project_issues_filed: 0,
          core_issues_filed: 0,
          downgraded_to_issue: 0,
          verify_failures: 0,
          skipped_duplicates: 0,
        })
      );

    await fetchMe();
    await fetchHealth();
    await fetchRuns({ status: "running", risk_level: "high", limit: 25, offset: 0 });
    await fetchRunDetail("run-1");
    await fetchRunEvents("run-1", 10);
    const artifact = await fetchRunArtifact("run-1", "art-1");
    expect(artifact).toBe("# Artifact Content");
    await cancelRun("run-1");
    await rerunRun("run-1", 1);
    await answerGate("run-1", "Use PostgreSQL");
    await pauseQueue();
    await resumeQueue();
    await fetchCapacity();
    await fetchKnobs();
    await updateKnob("concurrency", 2);
    await fetchConfig();
    await fetchPlugins();
    await fetchWidgets("7d");
    await fetchRetro();
    await triggerRetro("scan");

    expect(globalFetch).toHaveBeenCalledTimes(19);
    const runsCall = globalFetch.mock.calls[2];
    expect(runsCall[0]).toBe("/api/v1/runs?status=running&risk_level=high&limit=25&offset=0");
    expect((runsCall[1]?.headers as Record<string, string>)["Authorization"]).toBe(
      "Bearer alireza-token"
    );
    expect(runsCall[1]?.credentials).toBe("include");

    const rerunCall = globalFetch.mock.calls[7];
    expect(rerunCall[0]).toBe("/api/v1/runs/run-1/rerun");
    expect(JSON.parse(String(rerunCall[1]?.body))).toEqual({ start_tier: 1 });

    const answerCall = globalFetch.mock.calls[8];
    expect(answerCall[0]).toBe("/api/v1/runs/run-1/answer");
    expect(JSON.parse(String(answerCall[1]?.body))).toEqual({ answer: "Use PostgreSQL" });

    const knobCall = globalFetch.mock.calls[13];
    expect(knobCall[0]).toBe("/api/v1/knobs/concurrency");
    expect(knobCall[1]?.method).toBe("PATCH");
    expect(JSON.parse(String(knobCall[1]?.body))).toEqual({ value: 2 });

    const retroCall = globalFetch.mock.calls[18];
    expect(retroCall[0]).toBe("/api/v1/retro/run");
    expect(JSON.parse(String(retroCall[1]?.body))).toEqual({ mode: "scan" });
  });

  it("useEventStream reconnects on disconnect and triggers resync callback", async () => {
    vi.useFakeTimers();

    const firstEvent = {
      id: 42,
      run_id: "run-1",
      event_type: "step_started",
      actor_type: "system",
      actor_id: "scheduler",
      payload_json: "{\"step\":\"code\"}",
      created_at: "2026-11-22T12:00:00Z",
    };

    const secondEvent = {
      id: 43,
      run_id: "run-1",
      event_type: "step_finished",
      actor_type: "system",
      actor_id: "scheduler",
      payload_json: "{\"step\":\"code\",\"status\":\"done\"}",
      created_at: "2026-11-22T12:01:00Z",
    };

    const fetchMock = vi
      .fn<typeof fetch>()
      // Connection #1: emits event id 42, then stream drops (closes)
      .mockResolvedValueOnce(
        new Response(
          makeSSEStream([
            `id: 42\nevent: step_started\ndata: ${JSON.stringify(firstEvent)}\n\n`,
          ]),
          {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          }
        )
      )
      // Connection #2 (first reconnect): fails with 503 so we also verify exponential backoff
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: "temporarily unavailable" }), {
          status: 503,
          headers: { "Content-Type": "application/json" },
        })
      )
      // Connection #3 (second reconnect): succeeds, stays open, emits event id 43
      .mockResolvedValueOnce(
        new Response(
          makeSSEStream(
            [
              `: keepalive\n\n`,
              `id: 43\nevent: step_finished\ndata: ${JSON.stringify(secondEvent)}\n\n`,
            ],
            true
          ),
          {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          }
        )
      );

    const onResync = vi.fn();
    const onEvent = vi.fn();

    const { result, unmount } = renderHook(() =>
      useEventStream({
        token: "op-token",
        fetchImpl: fetchMock,
        onResync,
        onEvent,
        initialBackoffMs: 500,
        maxBackoffMs: 15000,
      })
    );

    // Flush initial stream consumption and disconnect (at t=10ms, timer scheduled for +500ms)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url1, init1] = fetchMock.mock.calls[0];
    expect(url1).toBe("/api/v1/events/stream");
    expect(init1?.credentials).toBe("include");
    expect((init1?.headers as Record<string, string>)["Authorization"]).toBe("Bearer op-token");

    expect(onEvent).toHaveBeenCalledTimes(1);
    expect(result.current.lastEventId).toBe(42);
    expect(result.current.events).toHaveLength(1);
    expect(result.current.status).toBe("reconnecting");
    // Initial connect does not invoke onResync
    expect(onResync).toHaveBeenCalledTimes(0);

    // Advance by 480ms (total 490ms): should NOT have reconnected yet (backoff = 500ms)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(480);
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Advance 10ms more (total 500ms) -> triggers reconnect #1 (which returns 503)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    const [, init2] = fetchMock.mock.calls[1];
    expect((init2?.headers as Record<string, string>)["Last-Event-ID"]).toBe("42");
    expect(result.current.status).toBe("reconnecting");

    // Second backoff should be doubled: 1000ms. Verify 999ms is too early
    await act(async () => {
      await vi.advanceTimersByTimeAsync(999);
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);

    // Advance 1ms more -> triggers reconnect #2 (returns 200 and stays open)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });

    expect(fetchMock).toHaveBeenCalledTimes(3);
    const [, init3] = fetchMock.mock.calls[2];
    expect((init3?.headers as Record<string, string>)["Last-Event-ID"]).toBe("42");
    expect(result.current.status).toBe("connected");
    expect(result.current.lastEventId).toBe(43);
    expect(result.current.events).toHaveLength(2);
    expect(onEvent).toHaveBeenCalledTimes(2);
    // Reconnect succeeded -> triggers snapshot reconciliation callback!
    expect(onResync).toHaveBeenCalledTimes(1);

    // Unmount aborts cleanly and schedules no further reconnects
    const signal3 = init3?.signal as AbortSignal;
    unmount();
    expect(signal3.aborted).toBe(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20000);
    });
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("App shell renders 5 navigation sections, queue badge, and operator identity", async () => {
    setOperatorToken("alireza-token");

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/me") {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              actor_type: "human",
              actor_id: "alireza",
              role: "operator",
            }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          )
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              project: "acme-app",
              tenant_caps: {
                cpu_limit: "2.0",
                memory_limit: "4g",
                io_weight: 100,
              },
              active_runs: 1,
              active_run_ids: ["run-1"],
              queue_paused: true,
              preemption: {
                admitting: true,
                preempted: false,
                load_avg_ratio: 0.25,
                free_mem_mb: 4096,
                healthy_streak: 3,
                checked_at: "2026-11-22T12:00:00Z",
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          )
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(
          new Response(JSON.stringify({ runs: [] }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          })
        );
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream([": keepalive\n\n"], true), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    render(createElement(App));

    expect(await screen.findByText("acme-app")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Runs/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Crew & Config/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Plugins/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Retro/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Queue & Capacity/i })).toBeInTheDocument();

    expect(screen.getByTestId("queue-status-badge")).toHaveTextContent("Queue: Paused");
    expect(screen.getByTestId("operator-identity")).toHaveTextContent("alireza");
    expect(screen.getByTestId("operator-identity")).toHaveTextContent("operator");
    expect(screen.getByTestId("sse-status-pill")).toHaveTextContent("SSE Live");
  });

  it("useEventStream resets Last-Event-ID and clears events when runId changes", async () => {
    vi.useFakeTimers();

    const run1Event = {
      id: 101,
      run_id: "run-1",
      event_type: "step_started",
      actor_type: "system",
      actor_id: "scheduler",
      payload_json: "{}",
      created_at: "2026-11-22T12:00:00Z",
    };
    const run2Event = {
      id: 5,
      run_id: "run-2",
      event_type: "run_queued",
      actor_type: "system",
      actor_id: "scheduler",
      payload_json: "{}",
      created_at: "2026-11-22T12:05:00Z",
    };

    const fetchMock = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        new Response(
          makeSSEStream(
            [`id: 101\nevent: step_started\ndata: ${JSON.stringify(run1Event)}\n\n`],
            true
          ),
          { status: 200, headers: { "Content-Type": "text/event-stream" } }
        )
      )
      .mockResolvedValueOnce(
        new Response(
          makeSSEStream(
            [`id: 5\nevent: run_queued\ndata: ${JSON.stringify(run2Event)}\n\n`],
            true
          ),
          { status: 200, headers: { "Content-Type": "text/event-stream" } }
        )
      );

    const { result, rerender, unmount } = renderHook(
      ({ runId }: { runId: string }) =>
        useEventStream({
          runId,
          token: "op-token",
          fetchImpl: fetchMock,
        }),
      { initialProps: { runId: "run-1" } }
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/v1/events/stream?run_id=run-1");
    expect(result.current.lastEventId).toBe(101);
    expect(result.current.events).toHaveLength(1);
    expect(result.current.events[0].run_id).toBe("run-1");

    // Switch to run-2: must reset Last-Event-ID and clear old run-1 events
    rerender({ runId: "run-2" });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    expect(fetchMock).toHaveBeenCalledTimes(2);
    const [url2, init2] = fetchMock.mock.calls[1];
    expect(url2).toBe("/api/v1/events/stream?run_id=run-2");
    expect((init2?.headers as Record<string, string>)["Last-Event-ID"]).toBeUndefined();
    expect(result.current.lastEventId).toBe(5);
    expect(result.current.events).toHaveLength(1);
    expect(result.current.events[0].run_id).toBe("run-2");

    unmount();
  });

  it("useEventStream stops retrying and calls onUnauthorized on 401/403", async () => {
    vi.useFakeTimers();

    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      new Response(JSON.stringify({ error: "unauthorized" }), {
        status: 401,
        headers: { "Content-Type": "application/json" },
      })
    );
    const onUnauthorized = vi.fn();

    const { result, unmount } = renderHook(() =>
      useEventStream({
        token: "bad-token",
        fetchImpl: fetchMock,
        onUnauthorized,
        initialBackoffMs: 500,
      })
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    expect(result.current.status).toBe("disconnected");
    expect(onUnauthorized).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10000);
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    unmount();
  });

  it("api client checks existing headers case-insensitively without duplicating", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    );

    const client = new FactoryAPIClient({
      token: "default-token",
      fetchImpl: fetchMock,
    });

    // Use custom lowercase headers via public method or request override
    await (client as unknown as {
      request: <T>(path: string, init?: RequestInit) => Promise<T>;
    }).request("/api/v1/runs/run-1/answer", {
      method: "POST",
      headers: {
        authorization: "Bearer custom-token",
        "content-type": "application/custom+json",
      },
      body: JSON.stringify({ answer: "yes" }),
    });

    const [, init] = fetchMock.mock.calls[0];
    const hdrs = init?.headers as Record<string, string>;
    expect(hdrs["authorization"]).toBe("Bearer custom-token");
    expect(hdrs["Authorization"]).toBeUndefined();
    expect(hdrs["content-type"]).toBe("application/custom+json");
    expect(hdrs["Content-Type"]).toBeUndefined();
  });

  it("renders waiting_quota with amber badge styling and extracts Antigravity quota summary", () => {
    const classes = runStatusBadgeClasses("waiting_quota");
    expect(classes).toContain("amber");
    expect(classes).not.toContain("rose");

    expect(
      extractStepSummary(
        JSON.stringify({
          summary: "waiting: Antigravity quota",
          quota_waiting: true,
          quota_harness: "antigravity",
        })
      )
    ).toBe("waiting: Antigravity quota");
    expect(extractStepSummary("{}")).toBeNull();
    expect(extractStepSummary("not-json")).toBeNull();
  });

  it("api client fetches step raw output and builds artifact download URLs", async () => {
    const rawPayload = {
      step_name: "spec",
      harness: "codex",
      model: "sol",
      exit_code: 0,
      stdout: "I replied in prose without JSON",
      stderr: "warning: parse failed",
      error: "failed to parse planner output",
    };
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      new Response(JSON.stringify(rawPayload), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      })
    );

    const client = new FactoryAPIClient({
      baseUrl: "http://localhost:8080",
      token: "op-token",
      fetchImpl: fetchMock,
    });

    const got = await client.fetchStepRawOutput("run-1", "step-1");
    expect(got).toEqual(rawPayload);
    expect(fetchMock.mock.calls[0][0]).toBe(
      "http://localhost:8080/api/v1/runs/run-1/steps/step-1/raw-output"
    );

    expect(client.getRunArtifactUrl("run-1", "art-1")).toBe(
      "http://localhost:8080/api/v1/runs/run-1/artifacts/art-1"
    );
    expect(client.getRunArtifactUrl("run-1", "art-1", true)).toBe(
      "http://localhost:8080/api/v1/runs/run-1/artifacts/art-1?download=1"
    );
  });

  it("updateConfig sends PUT /api/v1/config with JSON body and Bearer auth", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          read_only: false,
          editable: true,
          config: null,
          lock: null,
          changed_sections: ["verify"],
          restart_required: [],
        }),
        {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }
      )
    );

    const client = new FactoryAPIClient({
      token: "op-token",
      fetchImpl: fetchMock,
    });

    const res = await client.updateConfig({
      verify: { test: "go test -race ./...", lint: "golangci-lint run" },
    });

    expect(res.changed_sections).toEqual(["verify"]);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/v1/config");
    expect(init?.method).toBe("PUT");
    expect((init?.headers as Record<string, string>)["Authorization"]).toBe(
      "Bearer op-token"
    );
    expect(JSON.parse(String(init?.body))).toEqual({
      verify: { test: "go test -race ./...", lint: "golangci-lint run" },
    });
  });

  it("submitTask posts to /api/v1/submit with Bearer auth", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          run_id: "run-sub-1",
          issue_number: 311,
          issue_url: "https://github.com/acme/demo/issues/311",
        }),
        {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }
      )
    );

    const client = new FactoryAPIClient({
      token: "op-token",
      fetchImpl: fetchMock,
    });

    const res = await client.submitTask({
      title: "Fix queue backoff jitter",
      body: "Use bounded exponential jitter",
      labels: ["backend"],
    });

    expect(res).toEqual({
      run_id: "run-sub-1",
      issue_number: 311,
      issue_url: "https://github.com/acme/demo/issues/311",
    });
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/v1/submit");
    expect(init?.method).toBe("POST");
    expect((init?.headers as Record<string, string>)["Authorization"]).toBe(
      "Bearer op-token"
    );
    expect(JSON.parse(String(init?.body))).toEqual({
      title: "Fix queue backoff jitter",
      body: "Use bounded exponential jitter",
      labels: ["backend"],
    });
  });
});
