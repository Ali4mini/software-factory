import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import App from "../App";
import { ChatDrawer } from "../components/ChatDrawer";
import {
  ChatMessage,
  ChatSession,
  FactoryAPIClient,
  Principal,
  setOperatorToken,
} from "../api/client";

const OPERATOR_PRINCIPAL: Principal = {
  actor_type: "human",
  actor_id: "alireza",
  role: "operator",
};

function okJSON(payload: unknown, status = 200): Response {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function requestURL(input: RequestInfo | URL): string {
  if (typeof input === "string") return input;
  if (input instanceof URL) return input.toString();
  return input.url;
}

function makeSSEStream(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk));
      }
      controller.close();
    },
  });
}

describe("Chat API Client & ChatDrawer", () => {
  beforeEach(() => {
    setOperatorToken("op-alireza-token");
    window.localStorage.clear();
    window.location.hash = "";
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("FactoryAPIClient handles chat CRUD and SSE streaming events", async () => {
    const session: ChatSession = {
      id: "sess-1",
      title: "Failure investigation",
      actor_id: "alireza",
      created_at: "2026-11-25T10:00:00Z",
      updated_at: "2026-11-25T10:00:00Z",
    };
    const userMsg: ChatMessage = {
      id: 10,
      session_id: "sess-1",
      role: "user",
      content: "Why did run-42 fail?",
      citations: [],
      tokens_in: 0,
      tokens_out: 0,
      created_at: "2026-11-25T10:00:01Z",
    };
    const assistantMsg: ChatMessage = {
      id: 11,
      session_id: "sess-1",
      role: "assistant",
      content: "Run #/runs/run-42 failed during verify.",
      citations: [{ kind: "run", id: "run-42", run_id: "run-42", label: "run-42" }],
      model: "claude-sonnet-4-5",
      tokens_in: 120,
      tokens_out: 30,
      created_at: "2026-11-25T10:00:02Z",
    };

    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = requestURL(input);
      const method = init?.method ?? "GET";

      if (url === "/api/v1/chat/sessions" && method === "GET") {
        return okJSON({ sessions: [session] });
      }
      if (url === "/api/v1/chat/sessions" && method === "POST") {
        return okJSON(session, 201);
      }
      if (url === "/api/v1/chat/sessions/sess-1/messages" && method === "GET") {
        return okJSON({ session, messages: [userMsg, assistantMsg] });
      }
      if (url === "/api/v1/chat/sessions/sess-1/messages" && method === "POST") {
        const sse = makeSSEStream([
          `event: user_message\ndata: ${JSON.stringify(userMsg)}\n\n`,
          `event: delta\ndata: ${JSON.stringify({ text: "Run #/runs/run-42 " })}\n\n`,
          `event: delta\ndata: ${JSON.stringify({ text: "failed during verify." })}\n\n`,
          `event: done\ndata: ${JSON.stringify(assistantMsg)}\n\n`,
        ]);
        return new Response(sse, {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      }
      if (url === "/api/v1/chat/sessions/sess-1" && method === "DELETE") {
        return new Response(null, { status: 204 });
      }
      return new Response("not found", { status: 404 });
    });

    const client = new FactoryAPIClient({ fetchImpl: fetchMock });

    const listRes = await client.listChatSessions();
    expect(listRes.sessions).toHaveLength(1);
    expect(listRes.sessions[0].id).toBe("sess-1");

    const created = await client.createChatSession("Failure investigation");
    expect(created.id).toBe("sess-1");

    const detail = await client.getChatSessionMessages("sess-1");
    expect(detail.messages).toHaveLength(2);

    const deltas: string[] = [];
    let receivedUser: ChatMessage | undefined;
    let receivedDone: ChatMessage | undefined;
    const finalMsg = await client.sendChatMessage("sess-1", "Why did run-42 fail?", {
      onUserMessage: (m) => {
        receivedUser = m;
      },
      onDelta: (t) => deltas.push(t),
      onDone: (m) => {
        receivedDone = m;
      },
    });

    expect(receivedUser?.id).toBe(10);
    expect(deltas.join("")).toBe("Run #/runs/run-42 failed during verify.");
    expect(receivedDone?.citations?.[0]?.run_id).toBe("run-42");
    expect(finalMsg?.id).toBe(11);

    await expect(client.deleteChatSession("sess-1")).resolves.toBeDefined();
  });

  it("ChatDrawer renders starter prompts, streams replies, and navigates on #/runs/{id} citations", async () => {
    const createdSession: ChatSession = {
      id: "sess-new",
      title: "Why did the last run fail?",
      actor_id: "alireza",
      created_at: "2026-11-25T10:00:00Z",
      updated_at: "2026-11-25T10:00:00Z",
    };

    const userMsg: ChatMessage = {
      id: 1,
      session_id: "sess-new",
      role: "user",
      content: "Why did the last run fail?",
      citations: [],
      tokens_in: 0,
      tokens_out: 0,
      created_at: "2026-11-25T10:00:01Z",
    };

    const assistantMsg: ChatMessage = {
      id: 2,
      session_id: "sess-new",
      role: "assistant",
      content: "See #/runs/run-99 for the verify failure log.",
      citations: [{ kind: "run", id: "run-99", run_id: "run-99", label: "Run #99" }],
      model: "claude-sonnet-4-5",
      tokens_in: 80,
      tokens_out: 24,
      created_at: "2026-11-25T10:00:02Z",
    };

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = requestURL(input);
      const method = init?.method ?? "GET";

      if (url === "/api/v1/chat/sessions" && method === "GET") {
        return okJSON({ sessions: [] });
      }
      if (url === "/api/v1/chat/sessions" && method === "POST") {
        return okJSON(createdSession, 201);
      }
      if (url === "/api/v1/chat/sessions/sess-new/messages" && method === "POST") {
        const sse = makeSSEStream([
          `event: user_message\ndata: ${JSON.stringify(userMsg)}\n\n`,
          `event: delta\ndata: ${JSON.stringify({ text: "See #/runs/run-99 " })}\n\n`,
          `event: done\ndata: ${JSON.stringify(assistantMsg)}\n\n`,
        ]);
        return new Response(sse, {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      }
      return new Response("not found", { status: 404 });
    });

    const onSelectRun = vi.fn();
    const onClose = vi.fn();

    render(
      <ChatDrawer open={true} onClose={onClose} onSelectRun={onSelectRun} />
    );

    const starterChip = await screen.findByRole("button", {
      name: "Why did the last run fail?",
    });
    fireEvent.click(starterChip);

    const citationLink = await screen.findByRole("link", { name: "Run #99" });
    expect(citationLink).toHaveAttribute("href", "#/runs/run-99");

    fireEvent.click(citationLink);
    expect(onSelectRun).toHaveBeenCalledWith("run-99");
  });

  it("ChatDrawer supports Enter-to-send, Shift+Enter newline, session switching, and deletion", async () => {
    const sess1: ChatSession = {
      id: "sess-a",
      title: "First chat",
      actor_id: "alireza",
      created_at: "2026-11-25T09:00:00Z",
      updated_at: "2026-11-25T09:00:00Z",
    };

    const messagesForA: ChatMessage[] = [
      {
        id: 1,
        session_id: "sess-a",
        role: "user",
        content: "Status?",
        citations: [],
        tokens_in: 0,
        tokens_out: 0,
        created_at: "2026-11-25T09:00:01Z",
      },
      {
        id: 2,
        session_id: "sess-a",
        role: "assistant",
        content: "All healthy.",
        citations: [],
        tokens_in: 10,
        tokens_out: 5,
        created_at: "2026-11-25T09:00:02Z",
      },
    ];

    let deletedId: string | null = null;
    let postedContent: string | null = null;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = requestURL(input);
      const method = init?.method ?? "GET";

      if (url === "/api/v1/chat/sessions" && method === "GET") {
        return okJSON({ sessions: [sess1] });
      }
      if (url === "/api/v1/chat/sessions/sess-a/messages" && method === "GET") {
        return okJSON({ session: sess1, messages: messagesForA });
      }
      if (url === "/api/v1/chat/sessions/sess-a/messages" && method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as { content: string };
        postedContent = body.content;
        const userMsg: ChatMessage = {
          id: 3,
          session_id: "sess-a",
          role: "user",
          content: body.content,
          citations: [],
          tokens_in: 0,
          tokens_out: 0,
          created_at: "2026-11-25T09:05:00Z",
        };
        const reply: ChatMessage = {
          id: 4,
          session_id: "sess-a",
          role: "assistant",
          content: "Queue is running.",
          citations: [],
          tokens_in: 15,
          tokens_out: 8,
          created_at: "2026-11-25T09:05:01Z",
        };
        return new Response(
          makeSSEStream([
            `event: user_message\ndata: ${JSON.stringify(userMsg)}\n\n`,
            `event: done\ndata: ${JSON.stringify(reply)}\n\n`,
          ]),
          { status: 200, headers: { "Content-Type": "text/event-stream" } }
        );
      }
      if (url === "/api/v1/chat/sessions/sess-a" && method === "DELETE") {
        deletedId = "sess-a";
        return new Response(null, { status: 204 });
      }
      return new Response("not found", { status: 404 });
    });

    render(<ChatDrawer open={true} onClose={vi.fn()} onSelectRun={vi.fn()} />);

    expect(await screen.findByText("All healthy.")).toBeInTheDocument();

    const input = screen.getByTestId("chat-input") as HTMLTextAreaElement;
    fireEvent.change(input, { target: { value: "Line 1" } });
    // Shift+Enter should NOT send
    fireEvent.keyDown(input, { key: "Enter", shiftKey: true });
    expect(postedContent).toBeNull();

    // Enter without Shift sends
    fireEvent.keyDown(input, { key: "Enter", shiftKey: false });
    await waitFor(() => expect(postedContent).toBe("Line 1"));
    expect(await screen.findByText("Queue is running.")).toBeInTheDocument();

    // Delete session
    const deleteBtn = screen.getByTestId("chat-delete-session-btn");
    fireEvent.click(deleteBtn);
    await waitFor(() => expect(deletedId).toBe("sess-a"));
    expect(await screen.findByText("Starter prompts")).toBeInTheDocument();
  });

  it("App header toggle and CommandPalette open the ChatDrawer", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = requestURL(input);
      if (url === "/api/v1/me") {
        return okJSON(OPERATOR_PRINCIPAL);
      }
      if (url === "/api/v1/capacity") {
        return okJSON({
          project: "demo-app",
          tenant_caps: { cpu_limit: "2", memory_limit: "4g", io_weight: 100 },
          active_runs: 0,
          active_run_ids: [],
          queue_paused: false,
          preemption: {
            admitting: true,
            preempted: false,
            load_avg_ratio: 0.2,
            free_mem_mb: 8192,
            healthy_streak: 3,
            checked_at: "2026-11-25T10:00:00Z",
          },
        });
      }
      if (url.startsWith("/api/v1/runs")) {
        return okJSON({ runs: [] });
      }
      if (url === "/api/v1/config") {
        return okJSON({ config: {} });
      }
      if (url === "/api/v1/health") {
        return okJSON({ ok: true, status: "ok", sqlite: { ok: true }, plugins: {} });
      }
      if (url === "/api/v1/sandbox/status") {
        return okJSON({ configured: false, ready: true, can_build: false });
      }
      if (url === "/api/v1/events/stream") {
        return new Response(makeSSEStream([]), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      }
      if (url === "/api/v1/chat/sessions") {
        return okJSON({ sessions: [] });
      }
      return new Response("not found", { status: 404 });
    });

    render(<App />);

    const toggleBtn = await screen.findByTestId("chat-drawer-toggle");
    fireEvent.click(toggleBtn);

    expect(await screen.findByTestId("chat-drawer")).toBeInTheDocument();

    // Close via Escape
    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() =>
      expect(screen.queryByTestId("chat-drawer")).not.toBeInTheDocument()
    );

    // Open via CommandPalette (Cmd+K -> Open Factory Assistant)
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    const chatAction = await screen.findByText("Open Factory Assistant");
    fireEvent.click(chatAction);

    expect(await screen.findByTestId("chat-drawer")).toBeInTheDocument();
  });

  it("ChatDrawer resets state on operator switch/sign-out and retries failed session load on reopen", async () => {
    let failSessions = true;
    const aliceSess: ChatSession = {
      id: "sess-alice",
      title: "Alice Session",
      actor_id: "alice",
      created_at: "2026-11-25T10:00:00Z",
      updated_at: "2026-11-25T10:00:00Z",
    };
    const bobSess: ChatSession = {
      id: "sess-bob",
      title: "Bob Session",
      actor_id: "bob",
      created_at: "2026-11-25T10:01:00Z",
      updated_at: "2026-11-25T10:01:00Z",
    };
    let currentActor = "alice";

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = requestURL(input);
      if (url === "/api/v1/chat/sessions") {
        if (failSessions) {
          return okJSON({ error: "temporary outage" }, 500);
        }
        return okJSON({
          sessions: currentActor === "alice" ? [aliceSess] : [bobSess],
        });
      }
      if (url === "/api/v1/chat/sessions/sess-alice/messages") {
        return okJSON({
          session: aliceSess,
          messages: [
            {
              id: 1,
              session_id: "sess-alice",
              role: "assistant",
              content: "Alice secret reply",
              citations: [],
              tokens_in: 0,
              tokens_out: 0,
              created_at: "2026-11-25T10:00:01Z",
            },
          ],
        });
      }
      if (url === "/api/v1/chat/sessions/sess-bob/messages") {
        return okJSON({ session: bobSess, messages: [] });
      }
      return new Response("not found", { status: 404 });
    });

    const onClose = vi.fn();
    const onSelectRun = vi.fn();

    const { rerender } = render(
      <ChatDrawer
        open={true}
        onClose={onClose}
        onSelectRun={onSelectRun}
        actorId="alice"
      />
    );

    // Initial load fails -> alert shown, and no misleading Context: subtitle
    expect(await screen.findByRole("alert")).toHaveTextContent("temporary outage");
    expect(screen.queryByText(/Context:/)).not.toBeInTheDocument();

    // Close and reopen -> retries refreshSessions and succeeds
    failSessions = false;
    rerender(
      <ChatDrawer
        open={false}
        onClose={onClose}
        onSelectRun={onSelectRun}
        actorId="alice"
      />
    );
    rerender(
      <ChatDrawer
        open={true}
        onClose={onClose}
        onSelectRun={onSelectRun}
        actorId="alice"
      />
    );

    expect(await screen.findByText("Alice secret reply")).toBeInTheDocument();

    // Sign out (actorId -> null) clears messages/sessions
    rerender(
      <ChatDrawer
        open={true}
        onClose={onClose}
        onSelectRun={onSelectRun}
        actorId={null}
      />
    );
    await waitFor(() =>
      expect(screen.queryByText("Alice secret reply")).not.toBeInTheDocument()
    );

    // Switch to bob -> loads Bob's sessions
    currentActor = "bob";
    rerender(
      <ChatDrawer
        open={true}
        onClose={onClose}
        onSelectRun={onSelectRun}
        actorId="bob"
      />
    );
    expect(await screen.findByText("Bob Session")).toBeInTheDocument();
  });
});
