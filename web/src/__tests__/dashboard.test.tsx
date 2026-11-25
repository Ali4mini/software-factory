import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import App from "../App";
import { RunsPage } from "../pages/RunsPage";
import { RunDetailPage } from "../pages/RunDetailPage";
import { CrewConfigPage } from "../pages/CrewConfigPage";
import { PluginsPage } from "../pages/PluginsPage";
import { RetroPage } from "../pages/RetroPage";
import { CapacityPage } from "../pages/CapacityPage";
import { AreaChart } from "../components/AreaChart";
import { Principal, setOperatorToken } from "../api/client";

const OPERATOR_PRINCIPAL: Principal = {
  actor_type: "human",
  actor_id: "alireza",
  role: "operator",
};

const ADMIN_PRINCIPAL: Principal = {
  actor_type: "human",
  actor_id: "admin-user",
  role: "admin",
};

const HERMES_PRINCIPAL: Principal = {
  actor_type: "agent",
  actor_id: "hermes:demo-app",
  role: "hermes",
};

function okJSON(payload: unknown): Response {
  return new Response(JSON.stringify(payload), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function makeSSEStream(chunks: string[], keepOpen = true): ReadableStream<Uint8Array> {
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

describe("Phase 4 Control-Plane Dashboard Pages", () => {
  beforeEach(() => {
    setOperatorToken("op-alireza-token");
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("RunsPage renders risk badges, auto-merge status, and subscription-safe usage stats", async () => {
    const runs = [
      {
        id: "run-low-1",
        issue_number: 101,
        issue_title: "Add health check metric",
        issue_url: "https://github.com/acme/demo/issues/101",
        branch: "factory/issue-101",
        pr_number: 201,
        pr_url: "https://github.com/acme/demo/pull/201",
        status: "merged",
        current_step: "release",
        current_tier: 0,
        attempt_count: 1,
        risk_level: "low",
        risk_reasons: [],
        tokens_in: 12000,
        tokens_out: 3400,
        estimated_cost_usd: 0,
        created_at: "2026-11-22T10:00:00Z",
        updated_at: "2026-11-22T10:05:00Z",
        finished_at: "2026-11-22T10:05:00Z",
      },
      {
        id: "run-high-2",
        issue_number: 102,
        issue_title: "Update auth middleware permissions",
        issue_url: "https://github.com/acme/demo/issues/102",
        branch: "factory/issue-102",
        pr_number: 202,
        pr_url: "https://github.com/acme/demo/pull/202",
        status: "held_for_human",
        current_step: "release",
        current_tier: 1,
        attempt_count: 2,
        risk_level: "high",
        risk_reasons: ["protected path: internal/auth/**", "agent risk flag"],
        tokens_in: 8000,
        tokens_out: 2100,
        estimated_cost_usd: 0,
        created_at: "2026-11-22T11:00:00Z",
        updated_at: "2026-11-22T11:08:00Z",
        finished_at: "2026-11-22T11:08:00Z",
      },
      {
        id: "run-badurl-3",
        issue_number: 103,
        issue_title: "Sanitize external URLs",
        issue_url: "javascript:alert(1)",
        branch: "factory/issue-103",
        status: "running",
        current_step: "build",
        current_tier: 0,
        attempt_count: 1,
        risk_level: "low",
        risk_reasons: [],
        created_at: "2026-11-22T11:30:00Z",
        updated_at: "2026-11-22T11:31:00Z",
      },
    ];

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.startsWith("/api/v1/widgets")) {
        return Promise.resolve(
          okJSON({
            widgets: [
              {
                plugin: "dora-metrics",
                title: "Delivery Metrics",
                kind: "stat-cards",
                data: {
                  lead_time_hours: 1.4,
                  auto_merge_rate: "78%",
                },
              },
              {
                plugin: "broken-widget",
                error: "upstream timeout",
              },
            ],
          })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(okJSON({ runs }));
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const onSelectRun = vi.fn();
    render(<RunsPage runs={runs} onSelectRun={onSelectRun} />);

    // Verify risk badges & reasons
    expect(await screen.findByText("Add health check metric")).toBeInTheDocument();
    expect(screen.getByText("Update auth middleware permissions")).toBeInTheDocument();
    expect(screen.getAllByText(/low/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/high/i).length).toBeGreaterThan(0);
    expect(screen.getByText(/protected path: internal\/auth\/\*\*/i)).toBeInTheDocument();

    // Verify auto-merge vs held for human review indicators
    expect(screen.getByText("Auto-merged")).toBeInTheDocument();
    expect(screen.getByText("Held for human review")).toBeInTheDocument();
    expect(screen.getByText("Auto-merge eligible")).toBeInTheDocument();

    // Verify Review Focus #5: cost=0 renders "Subscription / N/A", never "$0.00"
    expect(screen.getAllByText("Subscription / N/A").length).toBeGreaterThan(0);
    expect(screen.queryByText("$0.00")).not.toBeInTheDocument();
    expect(screen.getByText(/25,500/)).toBeInTheDocument();

    // Verify validated external links (https allowed, javascript: rejected)
    const prLink = screen.getByRole("link", { name: /PR #202/i });
    expect(prLink).toHaveAttribute("href", "https://github.com/acme/demo/pull/202");
    expect(screen.queryByRole("link", { name: /#103/i })).not.toBeInTheDocument();

    // Verify declarative plugin widgets rendered safely
    expect(await screen.findByText("Delivery Metrics")).toBeInTheDocument();
    expect(screen.getByText("78%")).toBeInTheDocument();
    expect(screen.getByText(/upstream timeout/i)).toBeInTheDocument();

    // Verify filters work
    fireEvent.change(screen.getByLabelText(/Risk filter/i), {
      target: { value: "high" },
    });
    expect(screen.queryByText("Add health check metric")).not.toBeInTheDocument();
    expect(screen.getByText("Update auth middleware permissions")).toBeInTheDocument();

    // Clicking run opens RunDetailPage
    fireEvent.click(screen.getByText("Update auth middleware permissions"));
    expect(onSelectRun).toHaveBeenCalledWith("run-high-2");
  });

  it("RunDetailPage displays step timeline, verify/review outputs, GitHub PR link, and waiting-human answer form", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/runs/run-wait-1") {
        return Promise.resolve(
          okJSON({
            run: {
              id: "run-wait-1",
              issue_number: 42,
              issue_title: "Add Redis rate limiter",
              issue_url: "https://github.com/acme/demo/issues/42",
              branch: "factory/issue-42",
              pr_number: 88,
              pr_url: "https://github.com/acme/demo/pull/88",
              status: "waiting_human",
              current_step: "spec",
              current_tier: 0,
              attempt_count: 1,
              risk_level: "high",
              risk_reasons: ["touches auth rate limits"],
              created_at: "2026-11-22T10:00:00Z",
              updated_at: "2026-11-22T10:02:00Z",
            },
            steps: [
              {
                id: "step-1",
                run_id: "run-wait-1",
                step_name: "spec",
                tier_index: 0,
                round: 1,
                status: "waiting_human",
                harness: "claude-code",
                model: "claude-sonnet-4-6",
                tokens_in: 4500,
                tokens_out: 900,
                estimated_cost_usd: 0,
                started_at: "2026-11-22T10:00:00Z",
                finished_at: "2026-11-22T10:01:15Z",
                summary_json: "{}",
              },
              {
                id: "step-2",
                run_id: "run-wait-1",
                step_name: "verify",
                tier_index: 0,
                round: 1,
                status: "completed",
                harness: "sandbox",
                model: "deterministic",
                tokens_in: 0,
                tokens_out: 0,
                estimated_cost_usd: 0,
                started_at: "2026-11-22T10:01:16Z",
                finished_at: "2026-11-22T10:01:40Z",
                summary_json: "{}",
              },
            ],
            artifacts: [
              {
                id: "art-verify",
                run_id: "run-wait-1",
                kind: "verify_log",
                content_path: "run-wait-1/verify.log",
                sha256: "abc123",
                metadata_json: "{}",
                created_at: "2026-11-22T10:01:40Z",
              },
              {
                id: "art-review",
                run_id: "run-wait-1",
                kind: "review_report",
                content_path: "run-wait-1/review.md",
                sha256: "def456",
                metadata_json: "{}",
                created_at: "2026-11-22T10:01:50Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/runs/run-wait-1/events") {
        return Promise.resolve(
          okJSON({
            run_id: "run-wait-1",
            events: [
              {
                id: 10,
                run_id: "run-wait-1",
                event_type: "planner_waiting_human",
                actor_type: "agent",
                actor_id: "planner",
                payload_json: '{"question":"Use sliding window or token bucket?"}',
                created_at: "2026-11-22T10:01:15Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/runs/run-wait-1/artifacts/art-verify") {
        return Promise.resolve(new Response("PASS: go test ./... (14 passed)", { status: 200 }));
      }
      if (url === "/api/v1/runs/run-wait-1/artifacts/art-review") {
        return Promise.resolve(new Response("Review OK: clean diff, 0 blockers", { status: 200 }));
      }
      if (url === "/api/v1/runs/run-wait-1/answer" && init?.method === "POST") {
        return Promise.resolve(
          okJSON({
            id: "run-wait-1",
            status: "queued",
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

    const { rerender } = render(
      <RunDetailPage
        runId="run-wait-1"
        principal={OPERATOR_PRINCIPAL}
        onBack={vi.fn()}
      />
    );

    expect(await screen.findByText(/Add Redis rate limiter/i)).toBeInTheDocument();
    expect(screen.getByText(/touches auth rate limits/i)).toBeInTheDocument();

    // Direct GitHub Issue & PR links
    expect(screen.getByRole("link", { name: /Issue #42/i })).toHaveAttribute(
      "href",
      "https://github.com/acme/demo/issues/42"
    );
    expect(screen.getByRole("link", { name: /PR #88/i })).toHaveAttribute(
      "href",
      "https://github.com/acme/demo/pull/88"
    );

    // Step timeline & subscription-safe cost
    expect(screen.getByText("claude-code")).toBeInTheDocument();
    expect(screen.getByText("claude-sonnet-4-6")).toBeInTheDocument();
    expect(screen.getAllByText("Subscription / N/A").length).toBeGreaterThan(0);

    // Artifacts viewer loads verify_log on click and allows switching to review_report
    fireEvent.click(screen.getByRole("button", { name: /verify_log/i }));
    expect(await screen.findByText(/PASS: go test \.\/\.\.\. \(14 passed\)/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /review_report/i }));
    expect(await screen.findByText(/Review OK: clean diff, 0 blockers/i)).toBeInTheDocument();

    // Live event log is collapsed by default and shows planner_waiting_human once opened
    fireEvent.click(screen.getByRole("button", { name: /Show Event Log/i }));
    expect(await screen.findByText("planner_waiting_human")).toBeInTheDocument();

    // Waiting-human clarification answer form calls answerGate
    const input = screen.getByLabelText(/Clarification Answer/i);
    fireEvent.change(input, { target: { value: "Use token bucket per IP" } });
    fireEvent.click(screen.getByRole("button", { name: /Submit Answer/i }));

    await waitFor(() => {
      const answerCall = fetchSpy.mock.calls.find(
        ([u, i]) => u === "/api/v1/runs/run-wait-1/answer" && i?.method === "POST"
      );
      expect(answerCall).toBeDefined();
      expect(JSON.parse(String(answerCall?.[1]?.body))).toEqual({
        answer: "Use token bucket per IP",
      });
    });
    expect(
      await screen.findByText(/Clarification answer submitted and run requeued/i)
    ).toBeInTheDocument();

    // Verify non-operator (hermes) cannot mutate
    rerender(
      <RunDetailPage
        runId="run-wait-1"
        principal={HERMES_PRINCIPAL}
        onBack={vi.fn()}
      />
    );
    expect(
      await screen.findByRole("button", { name: /Submit Answer/i })
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: /Cancel Run/i })
    ).toBeDisabled();
  });

  it("CrewConfigPage renders editable sections, keeps risk_policy strictly read-only, saves updates, and shows validation errors", async () => {
    const sampleConfig = {
      api_version: "v1",
      project: {
        name: "demo-app",
        repo: "acme/demo-app",
        default_branch: "main",
        branch_prefix: "factory/",
        trigger_label: "factory",
        waiting_label: "waiting-human",
        risky_label: "risky",
      },
      sandbox: {
        devcontainer_dir: ".devcontainer",
        cpu_limit: "2.0",
        memory_limit: "4g",
        io_weight: 100,
        work_dir: "/workspace",
        step_timeout: 900_000_000_000, // 15m in nanoseconds
      },
      verify: {
        build: "go build ./...",
        test: "go test ./...",
        lint: "golangci-lint run",
        custom: [{ name: "vet", command: "go vet ./..." }],
      },
      crew: {
        max_rounds_per_tier: 2,
        planner: {
          plugin: "builtin/planner",
          harness: "claude-code",
          tiers: [{ model: "claude-sonnet-4-6" }],
        },
        coder: {
          plugin: "builtin/coder",
          harness: "claude-code",
          tiers: [
            { model: "claude-sonnet-4-6" },
            { model: "claude-opus-4-6" },
          ],
        },
        reviewer: {
          plugin: "builtin/reviewer",
          harness: "claude-code",
          tiers: [{ model: "claude-sonnet-4-6" }],
        },
        release: {
          plugin: "builtin/release",
          auto_merge: true,
          merge_method: "squash",
        },
      },
      risk_policy: {
        paths: ["internal/auth/**", ".github/workflows/**"],
        labels: ["security"],
        max_files_changed: 15,
        max_lines_changed: 500,
        honor_agent_risk_flag: true,
      },
      retro: {
        enabled: true,
        plugin: "builtin/retro",
        harness: "claude-code",
        model: "claude-sonnet-4-6",
        scan_cron: "0 2 * * *",
        pr_cron: "0 3 * * 1",
        max_prs_per_week: 3,
        min_occurrences: 2,
        core_repo: "Ali4mini/software-factory",
      },
      preemption: {
        enabled: true,
        poll_interval: 10_000_000_000, // 10s in nanoseconds
        max_load_avg_ratio: 0.8,
        min_free_mem_mb: 1024,
        ci_process_patterns: ["act_runner"],
        ci_lock_files: ["/var/run/ci.lock"],
      },
      plugins: [{ name: "github", source: "builtin://github" }],
    };

    const sampleLock = {
      api_version: "v1",
      core_version: "0.4.0",
      plugins: [],
    };

    let putCallCount = 0;
    let lastPutBody: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.endsWith("/api/v1/config") && (!init?.method || init.method === "GET")) {
        return okJSON({
          read_only: false,
          editable: true,
          config: sampleConfig,
          lock: sampleLock,
          ports: {
            bind_addr: "127.0.0.1:8082",
            core_port: 8082,
            dashboard_addr: "127.0.0.1:8083",
            dashboard_port: 8083,
          },
          git_signing: {
            enabled: true,
            method: "ssh",
            sign_tags: true,
            key_configured: true,
          },
        });
      }
      if (url.endsWith("/api/v1/config") && init?.method === "PUT") {
        putCallCount += 1;
        lastPutBody = JSON.parse(String(init.body)) as Record<string, unknown>;
        if (putCallCount === 1) {
          return new Response(
            JSON.stringify({
              error: "invalid config: crew.coder.tiers[0].model is required",
            }),
            { status: 400, headers: { "Content-Type": "application/json" } }
          );
        }
        return okJSON({
          read_only: false,
          editable: true,
          config: {
            ...sampleConfig,
            verify: {
              ...sampleConfig.verify,
              test: "go test -race ./...",
            },
          },
          lock: sampleLock,
          changed_sections: ["verify"],
          restart_required: [],
          ports: {
            bind_addr: "127.0.0.1:8082",
            core_port: 8082,
            dashboard_addr: "127.0.0.1:8083",
            dashboard_port: 8083,
          },
          git_signing: {
            enabled: true,
            method: "ssh",
            sign_tags: true,
            key_configured: true,
          },
        });
      }
      return new Response("not found", { status: 404 });
    });

    render(<CrewConfigPage />);

    // Wait for editable form to load
    const repoInput = (await screen.findByLabelText(/Repository/i)) as HTMLInputElement;
    expect(repoInput.value).toBe("acme/demo-app");
    expect((screen.getByLabelText(/Step Timeout/i) as HTMLInputElement).value).toBe("15m");
    expect((screen.getByLabelText(/Poll Interval/i) as HTMLInputElement).value).toBe("10s");
    expect(screen.getByText("Factory Host Ports")).toBeInTheDocument();
    expect(screen.getByText("127.0.0.1:8082")).toBeInTheDocument();
    expect(screen.getByText("port 8082")).toBeInTheDocument();
    expect(screen.getByText("127.0.0.1:8083")).toBeInTheDocument();
    expect(screen.getByText("port 8083")).toBeInTheDocument();
    expect(screen.getByText("0.4.0")).toBeInTheDocument();
    expect(screen.getByText("Git Commit Signing")).toBeInTheDocument();
    expect(screen.getByText("method: ssh")).toBeInTheDocument();
    expect(screen.getByText("key configured")).toBeInTheDocument();

    // Verify risk_policy is strictly read-only with ZERO inputs/selects/textareas/buttons
    const riskSection = screen.getByTestId("risk-policy-section");
    expect(riskSection).toHaveTextContent(/Strictly read-only/i);
    expect(riskSection).toHaveTextContent(/edit factory\.yaml directly on the host/i);
    expect(riskSection).toHaveTextContent("internal/auth/**");
    expect(riskSection.querySelectorAll("input, textarea, select, button")).toHaveLength(0);

    // 1. Trigger a server validation error and verify it renders cleanly
    const testCmdInput = screen.getByLabelText(/Test Command/i);
    fireEvent.change(testCmdInput, { target: { value: "go test -race ./..." } });
    fireEvent.click(screen.getByRole("button", { name: /Save Configuration/i }));

    expect(
      await screen.findByText(/crew\.coder\.tiers\[0\]\.model is required/i)
    ).toBeInTheDocument();
    // Frontend must NEVER send risk_policy in PUT payload
    expect(lastPutBody).not.toBeNull();
    expect(lastPutBody).not.toHaveProperty("risk_policy");

    // 2. Save again and verify success confirmation
    fireEvent.click(screen.getByRole("button", { name: /Save Configuration/i }));
    expect(
      await screen.findByText(/Configuration saved to factory\.yaml \(verify\)/i)
    ).toBeInTheDocument();
  });

  it("PluginsPage renders plugin capabilities, permissions, and health read-only", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      okJSON({
        plugins: [
          {
            name: "github",
            builtin: true,
            started: true,
            version: "0.4.0",
            api: "^1",
            source: "builtin://github",
            provides: [{ kind: "source" }, { kind: "sink" }],
            hooks: ["on_run_finished"],
            permissions: {
              network: ["api.github.com"],
              secrets: ["FACTORY_GITHUB_TOKEN"],
              filesystem: "none",
            },
            health: { ok: true, detail: "authenticated" },
          },
          {
            name: "metrics-widget",
            builtin: false,
            started: true,
            version: "1.2.0",
            api: "^1",
            source: "https://github.com/acme/metrics-widget",
            manifest_sha256: "sha256:deadbeef",
            provides: [{ kind: "widget" }],
            hooks: [],
            permissions: {
              network: ["metrics.internal"],
              secrets: ["WIDGET_API_KEY"],
              filesystem: "readonly",
            },
            health: { ok: false, error: "timeout" },
          },
        ],
      })
    );

    render(<PluginsPage />);

    expect(await screen.findByText("github")).toBeInTheDocument();
    expect(screen.getByText("metrics-widget")).toBeInTheDocument();
    expect(screen.getByText("OK")).toBeInTheDocument();
    expect(screen.getByText("Degraded")).toBeInTheDocument();
    expect(screen.getByText("FACTORY_GITHUB_TOKEN")).toBeInTheDocument();
    expect(screen.getByText("api.github.com")).toBeInTheDocument();
    expect(screen.getByText("sha256:deadbeef")).toBeInTheDocument();
  });

  it("CapacityPage allows pausing queue and updating bounded runtime knobs", async () => {
    let paused = false;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "demo-app",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 1,
            active_run_ids: ["run-active-9"],
            queue_paused: paused,
            preemption: {
              admitting: !paused,
              preempted: false,
              load_avg_ratio: 0.32,
              free_mem_mb: 3500,
              active_ci_process: "",
              healthy_streak: 4,
              checked_at: "2026-11-22T12:00:00Z",
            },
          })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(
          okJSON({
            knobs: [
              {
                key: "concurrency",
                value: 1,
                default: 1,
                min: 1,
                max: 4,
                description: "Max concurrent run sandboxes",
                updated_by: "system",
                updated_at: "2026-11-22T10:00:00Z",
              },
              {
                key: "retro_max_prs_per_week",
                value: 3,
                default: 2,
                min: 0,
                max: 10,
                description: "Weekly retro PR cap",
                updated_by: "alireza",
                updated_at: "2026-11-22T10:00:00Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/queue/pause" && init?.method === "POST") {
        paused = true;
        return Promise.resolve(okJSON({ paused: true }));
      }
      if (url === "/api/v1/knobs/concurrency" && init?.method === "PATCH") {
        return Promise.resolve(
          okJSON({
            key: "concurrency",
            value: 3,
            default: 1,
            min: 1,
            max: 4,
            description: "Max concurrent run sandboxes",
            updated_by: "alireza",
            updated_at: "2026-11-22T12:05:00Z",
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const onCapacityChanged = vi.fn();
    render(
      <CapacityPage
        principal={OPERATOR_PRINCIPAL}
        onCapacityChanged={onCapacityChanged}
      />
    );

    expect(await screen.findByText("run-active-9")).toBeInTheDocument();
    expect(screen.getByText("3500 MB")).toBeInTheDocument();
    expect(screen.getByText("Admitting")).toBeInTheDocument();

    // Pause queue
    fireEvent.click(screen.getByRole("button", { name: /Pause Queue/i }));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalledWith(
        "/api/v1/queue/pause",
        expect.objectContaining({ method: "POST" })
      );
    });

    // Out-of-bounds knob value is rejected in UI before hitting API
    const concurrencyCard = screen.getByTestId("knob-card-concurrency");
    const knobInput = within(concurrencyCard).getByRole("spinbutton");
    const applyBtn = within(concurrencyCard).getByRole("button", { name: /Apply/i });

    fireEvent.change(knobInput, { target: { value: "99" } });
    fireEvent.click(applyBtn);
    expect(await within(concurrencyCard).findByText(/must be between 1 and 4/i)).toBeInTheDocument();
    expect(
      fetchSpy.mock.calls.some(([u]) => u === "/api/v1/knobs/concurrency")
    ).toBe(false);

    // Valid knob update calls PATCH /api/v1/knobs/concurrency
    fireEvent.change(knobInput, { target: { value: "3" } });
    fireEvent.click(applyBtn);

    await waitFor(() => {
      const patchCall = fetchSpy.mock.calls.find(
        ([u, i]) => u === "/api/v1/knobs/concurrency" && i?.method === "PATCH"
      );
      expect(patchCall).toBeDefined();
      expect(JSON.parse(String(patchCall?.[1]?.body))).toEqual({ value: 3 });
    });

    // Zero host shell / container management controls
    expect(screen.queryByRole("button", { name: /shell|restart container|deploy/i })).not.toBeInTheDocument();
  });

  it("RetroPage displays findings, weekly PR cap, and manual trigger button", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/retro") {
        return Promise.resolve(
          okJSON({
            enabled: true,
            scan_cron: "0 2 * * *",
            pr_cron: "0 3 * * 1",
            core_repo: "Ali4mini/software-factory",
            max_prs_per_week: 3,
            prs_used_last_7d: 1,
            cap_remaining: 2,
            running: false,
            actions: [
              {
                id: "act-1",
                pattern_hash: "sha256:aaa111",
                occurrences: 4,
                action_type: "project_pr",
                target_url: "https://github.com/acme/demo/pull/55",
                created_at: "2026-11-22T03:00:00Z",
              },
              {
                id: "act-2",
                pattern_hash: "sha256:bbb222",
                occurrences: 3,
                action_type: "core_issue",
                target_url: "https://github.com/Ali4mini/software-factory/issues/19",
                created_at: "2026-11-21T03:00:00Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/retro/run" && init?.method === "POST") {
        return Promise.resolve(
          okJSON({
            run_id: "retro-manual-1",
            mode: "apply",
            trigger_actor: "alireza",
            clusters_found: 2,
            weekly_pr_cap: 3,
            weekly_prs_used: 1,
            weekly_prs_remaining: 2,
            prs_opened: 1,
            project_issues_filed: 0,
            core_issues_filed: 0,
            downgraded_to_issue: 0,
            verify_failures: 0,
            skipped_duplicates: 0,
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    render(<RetroPage principal={OPERATOR_PRINCIPAL} />);

    expect(await screen.findByText("Ali4mini/software-factory")).toBeInTheDocument();
    expect(screen.getByText(/1 \/ 3/)).toBeInTheDocument();
    expect(screen.getByText(/2 remaining/i)).toBeInTheDocument();
    expect(screen.getByText("project_pr")).toBeInTheDocument();
    expect(screen.getByText("core_issue")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /pull\/55/i })).toHaveAttribute(
      "href",
      "https://github.com/acme/demo/pull/55"
    );

    fireEvent.click(screen.getByRole("button", { name: /Trigger Retro \(Apply\)/i }));

    await waitFor(() => {
      const runCall = fetchSpy.mock.calls.find(
        ([u, i]) => u === "/api/v1/retro/run" && i?.method === "POST"
      );
      expect(runCall).toBeDefined();
      expect(JSON.parse(String(runCall?.[1]?.body))).toEqual({ mode: "apply" });
    });

    expect(await screen.findByText(/retro-manual-1/i)).toBeInTheDocument();
  });

  it("RunDetailPage renders collapsible raw agent output per step and links failed steps & run_failed events", async () => {
    const rawOutputPayload = {
      step_name: "spec",
      harness: "codex",
      model: "sol",
      exit_code: 1,
      stdout: "I answered in plain prose with no JSON payload whatsoever.",
      stderr: "codex: exited with parse failure",
      error: "failed to parse planner output: no valid <<<FACTORY_JSON>>> block",
    };

    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/runs/run-fail-66") {
        return Promise.resolve(
          okJSON({
            run: {
              id: "run-fail-66",
              issue_number: 66,
              issue_title: "Planner parse failure diagnostics",
              issue_url: "https://github.com/acme/demo/issues/66",
              branch: "factory/issue-66",
              status: "failed",
              current_step: "spec",
              current_tier: 0,
              attempt_count: 5,
              risk_level: "low",
              risk_reasons: [],
              created_at: "2026-11-23T10:00:00Z",
              updated_at: "2026-11-23T10:01:00Z",
              finished_at: "2026-11-23T10:01:00Z",
            },
            steps: [
              {
                id: "step-spec-1",
                run_id: "run-fail-66",
                step_name: "spec",
                tier_index: 0,
                round: 1,
                status: "failed",
                harness: "codex",
                model: "sol",
                tokens_in: 500,
                tokens_out: 120,
                estimated_cost_usd: 0,
                started_at: "2026-11-23T10:00:00Z",
                finished_at: "2026-11-23T10:01:00Z",
                summary_json: JSON.stringify({
                  summary: "failed to parse planner output",
                  raw_output_artifact_id: "art-raw-1",
                  raw_output_artifact_kind: "raw_output",
                  raw_output_preview: "I answered in plain prose...",
                  truncated: true,
                  exit_code: 1,
                }),
              },
            ],
            artifacts: [
              {
                id: "art-raw-1",
                run_id: "run-fail-66",
                step_id: "step-spec-1",
                kind: "raw_output",
                content_path: "/data/artifacts/run-fail-66/raw_output-art-raw-1.json",
                sha256: "abcdef1234567890",
                metadata_json: '{"step_name":"spec","exit_code":1}',
                created_at: "2026-11-23T10:01:00Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/runs/run-fail-66/events") {
        return Promise.resolve(
          okJSON({
            run_id: "run-fail-66",
            events: [
              {
                id: 10,
                run_id: "run-fail-66",
                step_id: "step-spec-1",
                event_type: "run_failed",
                actor_type: "system",
                actor_id: "engine",
                payload_json: JSON.stringify({
                  reason: "planner returned failed: failed to parse planner output",
                  raw_output_artifact_id: "art-raw-1",
                  raw_output_artifact_kind: "raw_output",
                }),
                created_at: "2026-11-23T10:01:00Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/runs/run-fail-66/artifacts/art-raw-1") {
        return Promise.resolve(
          new Response(JSON.stringify(rawOutputPayload), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          })
        );
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream([], true), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    render(
      <RunDetailPage
        runId="run-fail-66"
        principal={OPERATOR_PRINCIPAL}
        onBack={() => {}}
      />
    );

    // Wait for step timeline to render; collapsible raw output starts collapsed.
    const toggleBtn = await screen.findByRole("button", { name: /^Raw output$/i });
    expect(toggleBtn).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("step-raw-output-step-spec-1")).not.toBeInTheDocument();

    // Event log is not pre-loaded until expanded.
    expect(
      fetchMock.mock.calls.some(([input]) =>
        String(input).includes("/api/v1/runs/run-fail-66/events")
      )
    ).toBe(false);

    // Failed step has a direct Inspect failure button, and run_failed event has a direct View raw output link once Event Log is opened.
    expect(screen.getByRole("button", { name: /Inspect failure/i })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Show Event Log/i }));
    expect(await screen.findByRole("button", { name: /View raw output \(art-raw-1\)/i })).toBeInTheDocument();

    // Expanding shows full stdout, stderr, exit code, truncated notice, and authenticated download button.
    fireEvent.click(toggleBtn);
    const panel = await screen.findByTestId("step-raw-output-step-spec-1");
    expect(within(panel).getByText(/exit 1/i)).toBeInTheDocument();
    expect(within(panel).getByText(/inline preview truncated/i)).toBeInTheDocument();
    expect(
      await within(panel).findByText(/I answered in plain prose with no JSON payload whatsoever\./)
    ).toBeInTheDocument();
    expect(
      within(panel).getByText(/codex: exited with parse failure/)
    ).toBeInTheDocument();

    const artifactFetchesBeforeToggle = fetchMock.mock.calls.filter(([input]) =>
      String(input).includes("/api/v1/runs/run-fail-66/artifacts/art-raw-1")
    ).length;

    // Clicking Hide output collapses it, and re-expanding via run_failed does NOT re-fetch the cached artifact.
    fireEvent.click(screen.getByRole("button", { name: /Hide output/i }));
    expect(screen.queryByTestId("step-raw-output-step-spec-1")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /View raw output \(art-raw-1\)/i }));
    const reopenedPanel = await screen.findByTestId("step-raw-output-step-spec-1");
    expect(reopenedPanel).toBeInTheDocument();

    const artifactFetchesAfterReopen = fetchMock.mock.calls.filter(([input]) =>
      String(input).includes("/api/v1/runs/run-fail-66/artifacts/art-raw-1")
    ).length;
    expect(artifactFetchesAfterReopen).toBe(artifactFetchesBeforeToggle);

    // Download full artifact uses authenticated fetch + Blob URL (not an unauthenticated <a href>).
    const origCreateObjectURL = URL.createObjectURL;
    const origRevokeObjectURL = URL.revokeObjectURL;
    const createObjectURLMock = vi.fn().mockReturnValue("blob:mock-artifact-url");
    const revokeObjectURLMock = vi.fn();
    URL.createObjectURL = createObjectURLMock;
    URL.revokeObjectURL = revokeObjectURLMock;
    try {
      const downloadBtn = within(reopenedPanel).getByRole("button", {
        name: /Download full artifact/i,
      });
      fireEvent.click(downloadBtn);
      await waitFor(() => {
        expect(createObjectURLMock).toHaveBeenCalledTimes(1);
        expect(revokeObjectURLMock).toHaveBeenCalledWith("blob:mock-artifact-url");
      });
    } finally {
      URL.createObjectURL = origCreateObjectURL;
      URL.revokeObjectURL = origRevokeObjectURL;
    }
  });

  it("RunDetailPage suppresses misleading exit 0 pill when a step timed out", async () => {
    const timedOutRaw = JSON.stringify({
      step_name: "build",
      harness: "codex",
      model: "gpt-5.3-codex",
      exit_code: 0,
      timed_out: true,
      stdout: "partial output before timeout",
      stderr: "context deadline exceeded",
      error: "step timed out",
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.endsWith("/api/v1/runs/run-timeout-1")) {
        return okJSON({
          run: {
            id: "run-timeout-1",
            issue_number: 88,
            issue_title: "Timed out build",
            issue_url: "https://github.com/acme/demo/issues/88",
            branch: "factory/issue-88",
            status: "failed",
            current_step: "build",
            risk_level: "low",
            risk_reasons: [],
            error_message: "step timed out",
            created_at: "2026-10-01T12:00:00Z",
            updated_at: "2026-10-01T12:05:00Z",
          },
          steps: [
            {
              id: "step-build-timeout",
              run_id: "run-timeout-1",
              step_name: "build",
              harness: "codex",
              model: "gpt-5.3-codex",
              tier_index: 0,
              round: 1,
              status: "failed",
              tokens_in: 100,
              tokens_out: 10,
              estimated_cost_usd: 0.01,
              summary_json: JSON.stringify({
                raw_output_artifact_id: "art-timeout-1",
                exit_code: -1,
              }),
              started_at: "2026-10-01T12:00:00Z",
              finished_at: "2026-10-01T12:05:00Z",
            },
          ],
          artifacts: [
            {
              id: "art-timeout-1",
              run_id: "run-timeout-1",
              step_id: "step-build-timeout",
              kind: "raw_output",
              content_path: "/tmp/artifacts/run-timeout-1/raw_output-art-timeout-1.json",
              sha256: "abc",
              metadata_json: "{}",
              created_at: "2026-10-01T12:05:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/runs/run-timeout-1/events")) {
        return okJSON({ events: [] });
      }
      if (url.includes("/api/v1/runs/run-timeout-1/artifacts/art-timeout-1")) {
        return new Response(timedOutRaw, {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/api/v1/runs/run-timeout-1/stream")) {
        return new Response(makeSSEStream([]), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      }
      throw new Error(`Unexpected fetch: ${url}`);
    });

    render(
      <RunDetailPage
        runId="run-timeout-1"
        principal={OPERATOR_PRINCIPAL}
        onBack={() => {}}
      />
    );

    const toggleBtn = await screen.findByRole("button", { name: /^Raw output$/i });
    fireEvent.click(toggleBtn);
    const panel = await screen.findByTestId("step-raw-output-step-build-timeout");
    expect(await within(panel).findByText(/^timed out$/i)).toBeInTheDocument();
    expect(within(panel).queryByText(/exit 0/i)).not.toBeInTheDocument();
  });

  it("RetroPage exposes collapsible raw output for failed triggers and recent retro runs", async () => {
    const brokenRetroRaw = JSON.stringify({
      step_name: "retro",
      harness: "claude-code",
      model: "claude-sonnet-4-6",
      exit_code: 1,
      stdout: "Here is my analysis in plain text instead of JSON.",
      stderr: "retro parse error",
      error: "retro: classify clusters: parse error",
    });

    let retroCalls = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method ?? "GET";
      if (url.endsWith("/api/v1/retro") && method === "GET") {
        retroCalls++;
        return okJSON({
          enabled: true,
          scan_cron: "0 3 * * *",
          pr_cron: "0 4 * * 1",
          core_repo: "acme/software-factory",
          max_prs_per_week: 3,
          prs_used_last_7d: 1,
          cap_remaining: 2,
          actions: [],
          recent_runs: [
            {
              run_id: "retro-run-fail-9",
              mode: "apply",
              status: "failed",
              error: "retro: classify clusters: parse error",
              raw_output_artifact_id: "art-retro-raw-9",
              created_at: "2026-10-02T03:00:00Z",
            },
          ],
          running: false,
        });
      }
      if (url.endsWith("/api/v1/retro/run") && method === "POST") {
        return new Response(
          JSON.stringify({
            error: "retro run failed: retro: classify clusters: parse error",
            run_id: "retro-run-fail-9",
            retro_run_id: "retro-run-fail-9",
            raw_output_artifact_id: "art-retro-raw-9",
          }),
          {
            status: 500,
            headers: { "Content-Type": "application/json" },
          }
        );
      }
      if (url.endsWith("/api/v1/runs/retro-run-fail-9/artifacts/art-retro-raw-9")) {
        return new Response(brokenRetroRaw, {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    render(<RetroPage principal={OPERATOR_PRINCIPAL} />);

    // Recent retro runs table renders the failed run with a Raw output toggle.
    expect(await screen.findByText("retro-run-fail-9")).toBeInTheDocument();
    const recentToggle = screen.getByRole("button", { name: /^Raw output$/i });
    fireEvent.click(recentToggle);

    const panel = await screen.findByTestId("retro-raw-output-art-retro-raw-9");
    expect(
      await within(panel).findByText(
        /Here is my analysis in plain text instead of JSON\./
      )
    ).toBeInTheDocument();
    expect(within(panel).getByText(/retro parse error/)).toBeInTheDocument();

    // Triggering a failing retro run surfaces the structured error and an Inspect failure raw output button.
    fireEvent.click(screen.getByRole("button", { name: /Trigger Retro \(Apply\)/i }));
    expect(
      await screen.findByRole("button", { name: /Inspect failure raw output/i })
    ).toBeInTheDocument();
    expect(retroCalls).toBeGreaterThanOrEqual(2);
  });

  it("CapacityPage displays two-tier concurrency, verify queue, and waiting-on-model vs waiting-for-slot", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "small-vps-app",
            tenant_caps: {
              backend: "host",
              cpu_limit: "1.0",
              memory_limit: "2g",
              io_weight: 100,
            },
            active_runs: 10,
            active_run_ids: [
              "run-1",
              "run-2",
              "run-3",
              "run-4",
              "run-5",
              "run-6",
              "run-7",
              "run-8",
              "run-9",
              "run-10",
            ],
            agent_active: 10,
            agent_limit: 12,
            verify_active: 2,
            verify_limit: 2,
            verify_queued: 3,
            verify_active_run_ids: ["run-1", "run-2"],
            verify_queued_run_ids: ["run-3", "run-4", "run-5"],
            waiting_slot: 4,
            waiting_model: 2,
            waiting_human: 1,
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.48,
              free_mem_mb: 3200,
              healthy_streak: 5,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(
          okJSON({
            knobs: [
              {
                key: "concurrency",
                value: 12,
                default: 10,
                min: 1,
                max: 32,
                description: "Maximum concurrent runs admitted on light agent slots",
              },
              {
                key: "verify_concurrency",
                value: 2,
                default: 2,
                min: 1,
                max: 32,
                description: "Maximum concurrent heavy verify (build/test/lint) executions",
              },
            ],
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const { rerender } = render(
      <CapacityPage principal={OPERATOR_PRINCIPAL} refreshTrigger={0} pollIntervalMs={0} />
    );

    const lightCard = await screen.findByTestId("light-tier-card");
    expect(within(lightCard).getByText("10 / 12")).toBeInTheDocument();

    const heavyCard = screen.getByTestId("heavy-tier-card");
    expect(within(heavyCard).getByText("2 / 2")).toBeInTheDocument();
    expect(within(heavyCard).getByText(/3 queued/i)).toBeInTheDocument();
    expect(within(heavyCard).getByText(/run-1, run-2/)).toBeInTheDocument();
    expect(screen.getByTestId("verify-queued-run-ids")).toHaveTextContent(
      "queued: run-3, run-4, run-5"
    );

    expect(screen.getByTestId("waiting-slot-count")).toHaveTextContent("4");
    expect(screen.getByTestId("waiting-model-count")).toHaveTextContent("2");
    expect(screen.getByTestId("verify-queued-count")).toHaveTextContent("3");
    expect(screen.getByText(/backend: host/i)).toBeInTheDocument();

    expect(screen.getByTestId("knob-card-concurrency")).toBeInTheDocument();
    expect(screen.getByTestId("knob-card-verify_concurrency")).toBeInTheDocument();

    const capacityCallsBefore = fetchSpy.mock.calls.filter(([u]) => u === "/api/v1/capacity").length;
    rerender(<CapacityPage principal={OPERATOR_PRINCIPAL} refreshTrigger={1} pollIntervalMs={0} />);
    await waitFor(() => {
      const capacityCallsAfter = fetchSpy.mock.calls.filter(([u]) => u === "/api/v1/capacity").length;
      expect(capacityCallsAfter).toBeGreaterThan(capacityCallsBefore);
    });
  });
});

describe("Dashboard Redesign (Issue #6)", () => {
  beforeEach(() => {
    setOperatorToken("op-alireza-token");
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  function buildSampleConfig() {
    return {
      api_version: "v1",
      project: {
        name: "acme-factory",
        repo: "acme/software-factory",
        default_branch: "main",
        branch_prefix: "factory/",
        trigger_label: "factory",
        waiting_label: "waiting-human",
        risky_label: "risky",
      },
      sandbox: {
        devcontainer_dir: ".devcontainer",
        cpu_limit: "2.0",
        memory_limit: "4g",
        io_weight: 100,
        work_dir: "/workspace",
        step_timeout: "15m",
      },
      verify: {
        build: "go build ./...",
        test: "go test ./...",
        lint: "golangci-lint run",
        custom: [],
      },
      crew: {
        max_rounds_per_tier: 2,
        planner: {
          plugin: "builtin/planner",
          harness: "claude-code",
          tiers: [{ model: "claude-sonnet-4-6" }],
        },
        coder: {
          plugin: "builtin/coder",
          harness: "codex",
          tiers: [{ model: "gpt-5.3-codex" }],
        },
        reviewer: {
          plugin: "builtin/reviewer",
          harness: "claude-code",
          tiers: [{ model: "claude-sonnet-4-6" }],
        },
        release: {
          plugin: "builtin/release",
          auto_merge: true,
          merge_method: "squash",
        },
      },
      risk_policy: {
        paths: ["internal/auth/**"],
        labels: ["security"],
        max_files_changed: 15,
        max_lines_changed: 500,
        honor_agent_risk_flag: true,
      },
      retro: {
        enabled: true,
        plugin: "builtin/retro",
        harness: "claude-code",
        model: "claude-sonnet-4-6",
        scan_cron: "0 2 * * *",
        pr_cron: "0 3 * * 1",
        max_prs_per_week: 3,
        min_occurrences: 2,
        core_repo: "Ali4mini/software-factory",
      },
      preemption: {
        enabled: true,
        poll_interval: "10s",
        max_load_avg_ratio: 0.8,
        min_free_mem_mb: 1024,
        ci_process_patterns: [],
        ci_lock_files: [],
      },
      plugins: [{ name: "github", source: "builtin://github" }],
    };
  }

  it("renders persistent Needs your attention strip across screens and quick-jumps to waiting_human run", async () => {
    const waitingRun = {
      id: "run-attn-42",
      issue_number: 42,
      issue_title: "Clarify OAuth callback domain",
      issue_url: "https://github.com/acme/demo/issues/42",
      branch: "factory/issue-42",
      status: "waiting_human",
      current_step: "spec",
      current_tier: 0,
      attempt_count: 1,
      risk_level: "low",
      risk_reasons: [],
      tokens_in: 1200,
      tokens_out: 450,
      estimated_cost_usd: 0.42,
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
    };

    const doneRun = {
      id: "run-ok-41",
      issue_number: 41,
      issue_title: "Add readiness check",
      issue_url: "https://github.com/acme/demo/issues/41",
      branch: "factory/issue-41",
      status: "merged",
      current_step: "release",
      current_tier: 0,
      attempt_count: 1,
      risk_level: "low",
      risk_reasons: [],
      tokens_in: 3000,
      tokens_out: 800,
      estimated_cost_usd: 1.15,
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
      finished_at: new Date().toISOString(),
    };

    const sampleConfig = buildSampleConfig();

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/me") {
        return Promise.resolve(okJSON(OPERATOR_PRINCIPAL));
      }
      if (url === "/api/v1/health") {
        return Promise.resolve(
          okJSON({ ok: true, status: "ok", version: "0.5.0", sqlite: { ok: true }, plugins: {} })
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "acme-factory",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 1,
            active_run_ids: ["run-attn-42"],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.3,
              free_mem_mb: 3200,
              healthy_streak: 3,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url.startsWith("/api/v1/runs/run-attn-42/events")) {
        return Promise.resolve(
          okJSON({
            run_id: "run-attn-42",
            events: [
              {
                id: 1,
                run_id: "run-attn-42",
                event_type: "planner_waiting_human",
                actor_type: "agent",
                actor_id: "planner",
                payload_json: '{"question":"Use wildcard callback URL or exact match?"}',
                created_at: "2026-11-24T12:00:00Z",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/runs/run-attn-42") {
        return Promise.resolve(
          okJSON({ run: waitingRun, steps: [], artifacts: [] })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(okJSON({ runs: [waitingRun, doneRun] }));
      }
      if (url === "/api/v1/config") {
        return Promise.resolve(
          okJSON({ read_only: false, editable: true, config: sampleConfig, lock: null })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(okJSON({ knobs: [] }));
      }
      if (url === "/api/v1/plugins") {
        return Promise.resolve(okJSON({ plugins: [] }));
      }
      if (url === "/api/v1/widgets") {
        return Promise.resolve(okJSON({ widgets: [] }));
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

    render(<App />);

    // Top-level layout & attention strip visible
    const strip = await screen.findByTestId("attention-strip");
    expect(within(strip).getByTestId("attention-strip-count")).toHaveTextContent("1");
    expect(within(strip).getByText("Needs your attention")).toBeInTheDocument();
    expect(screen.getByText("acme/software-factory")).toBeInTheDocument();
    expect(screen.getByTestId("factory-health-indicator")).toHaveTextContent("Factory healthy");
    expect(screen.getByTestId("weekly-spend-pill")).toHaveTextContent("$1.57");

    // Navigate to Plugins and verify attention strip remains persistent above content
    fireEvent.click(screen.getByRole("button", { name: /^Plugins$/i }));
    expect(await screen.findByText(/No plugins registered/i)).toBeInTheDocument();
    expect(screen.getByTestId("attention-strip")).toBeInTheDocument();

    // Mobile drawer opens navigation without breaking active attention state
    fireEvent.click(screen.getByRole("button", { name: /Open navigation menu/i }));
    expect(screen.getByRole("button", { name: /Close navigation menu/i })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Close navigation menu/i }));

    // Quick-jump from attention strip directly opens RunDetailPage with decision card
    fireEvent.click(within(screen.getByTestId("attention-strip")).getByRole("button", { name: /Review #42/i }));
    const decisionCard = await screen.findByTestId("human-decision-card");
    expect(
      within(decisionCard).getByText(/Use wildcard callback URL or exact match\?/i)
    ).toBeInTheDocument();
  });

  it("Cmd+K opens CommandPalette, toggles queue, navigates to Settings, and submits new tasks", async () => {
    let queuePaused = false;
    const sampleConfig = buildSampleConfig();

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/me") {
        return Promise.resolve(okJSON(OPERATOR_PRINCIPAL));
      }
      if (url === "/api/v1/health") {
        return Promise.resolve(
          okJSON({ ok: true, status: "ok", sqlite: { ok: true }, plugins: {} })
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "acme-factory",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: queuePaused,
            preemption: {
              admitting: !queuePaused,
              preempted: false,
              load_avg_ratio: 0.2,
              free_mem_mb: 4096,
              healthy_streak: 3,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url === "/api/v1/queue/pause" && init?.method === "POST") {
        queuePaused = true;
        return Promise.resolve(okJSON({ paused: true }));
      }
      if (url === "/api/v1/submit" && init?.method === "POST") {
        return Promise.resolve(
          okJSON({
            run_id: "run-new-99",
            issue_number: 99,
            issue_url: "https://github.com/acme/demo/issues/99",
          })
        );
      }
      if (url === "/api/v1/runs/run-new-99") {
        return Promise.resolve(
          okJSON({
            run: {
              id: "run-new-99",
              issue_number: 99,
              issue_title: "Queued via Cmd+K",
              issue_url: "https://github.com/acme/demo/issues/99",
              branch: "factory/issue-99",
              status: "queued",
              current_step: "spec",
              current_tier: 0,
              attempt_count: 0,
              risk_level: "low",
              risk_reasons: [],
              created_at: "2026-11-24T12:00:00Z",
              updated_at: "2026-11-24T12:00:00Z",
            },
            steps: [],
            artifacts: [],
          })
        );
      }
      if (url.startsWith("/api/v1/runs/run-new-99/events")) {
        return Promise.resolve(okJSON({ run_id: "run-new-99", events: [] }));
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(okJSON({ runs: [] }));
      }
      if (url === "/api/v1/config") {
        return Promise.resolve(
          okJSON({ read_only: false, editable: true, config: sampleConfig, lock: null })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(okJSON({ knobs: [] }));
      }
      if (url === "/api/v1/widgets") {
        return Promise.resolve(okJSON({ widgets: [] }));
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

    render(<App />);

    // 1. Runs empty state is shown cleanly when there are no runs
    expect(
      await screen.findByText(/Label a GitHub issue with/i)
    ).toBeInTheDocument();

    // 2. Open Cmd+K Command Palette via Meta+K
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    const palette = await screen.findByTestId("command-palette");
    const searchInput = within(palette).getByLabelText("Command palette search");

    // 3. Filter and trigger Pause Queue from CommandPalette
    fireEvent.change(searchInput, { target: { value: "Pause Queue" } });
    fireEvent.click(within(palette).getByRole("button", { name: /Pause Queue/i }));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalledWith(
        "/api/v1/queue/pause",
        expect.objectContaining({ method: "POST" })
      );
    });

    // 4. Open again via Ctrl+K and navigate to Settings
    fireEvent.keyDown(window, { key: "k", ctrlKey: true });
    const palette2 = await screen.findByTestId("command-palette");
    fireEvent.change(within(palette2).getByLabelText("Command palette search"), {
      target: { value: "Settings" },
    });
    fireEvent.click(within(palette2).getByRole("button", { name: /Go to Settings/i }));
    expect(await screen.findByTestId("risk-policy-section")).toBeInTheDocument();

    // 5. Open Command Palette, select Submit New Task, and create a new run
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    const palette3 = await screen.findByTestId("command-palette");
    fireEvent.click(within(palette3).getByRole("button", { name: /Submit New Task/i }));

    const dialog = await screen.findByRole("dialog", { name: /Submit New Task/i });
    fireEvent.change(within(dialog).getByLabelText(/^Title$/i), {
      target: { value: "Queued via Cmd+K" },
    });
    fireEvent.change(within(dialog).getByLabelText(/Specification/i), {
      target: { value: "Ensure keyboard palette submits cleanly" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: /^Submit Task$/i }));

    await waitFor(() => {
      const submitCall = fetchSpy.mock.calls.find(
        ([u, i]) => u === "/api/v1/submit" && i?.method === "POST"
      );
      expect(submitCall).toBeDefined();
      expect(JSON.parse(String(submitCall?.[1]?.body))).toMatchObject({
        title: "Queued via Cmd+K",
        body: "Ensure keyboard palette submits cleanly",
      });
    });

    expect(await screen.findByText(/#99 Queued via Cmd\+K/i)).toBeInTheDocument();
  });

  it("renders centered single-card sign-in screen when auth is required (401)", async () => {
    setOperatorToken(null);
    let authed = false;

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/me") {
        if (!authed) {
          return Promise.resolve(
            new Response(JSON.stringify({ error: "unauthorized" }), {
              status: 401,
              headers: { "Content-Type": "application/json" },
            })
          );
        }
        return Promise.resolve(okJSON(OPERATOR_PRINCIPAL));
      }
      if (url === "/api/v1/capacity") {
        if (!authed) {
          return Promise.resolve(new Response("{}", { status: 401 }));
        }
        return Promise.resolve(
          okJSON({
            project: "acme-secure",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.1,
              free_mem_mb: 4096,
              healthy_streak: 3,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(okJSON({ runs: [] }));
      }
      if (url === "/api/v1/widgets") {
        return Promise.resolve(okJSON({ widgets: [] }));
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream([], true), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    render(<App />);

    const signInScreen = await screen.findByTestId("sign-in-screen");
    expect(within(signInScreen).getByLabelText(/Operator Bearer Token/i)).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: /Control plane sections/i })).not.toBeInTheDocument();

    authed = true;
    fireEvent.change(within(signInScreen).getByLabelText(/Operator Bearer Token/i), {
      target: { value: "fresh-operator-token" },
    });
    fireEvent.click(within(signInScreen).getByRole("button", { name: /Sign in with Token/i }));

    expect(await screen.findByText("acme-secure")).toBeInTheDocument();
    expect(screen.queryByTestId("sign-in-screen")).not.toBeInTheDocument();
  });

  it("CrewConfigPage view='crew' shows all 5 role cards + Runtime Knobs, and RetroPage/CapacityPage render SVG charts and empty states", async () => {
    const sampleConfig = buildSampleConfig();

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/config") {
        return Promise.resolve(
          okJSON({ read_only: false, editable: true, config: sampleConfig, lock: null })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(
          okJSON({
            knobs: [
              {
                key: "concurrency",
                value: 2,
                default: 1,
                min: 1,
                max: 4,
                description: "Max concurrent run sandboxes",
              },
              {
                key: "retro_max_prs_per_week",
                value: 3,
                default: 2,
                min: 0,
                max: 10,
                description: "Weekly retro PR cap",
              },
            ],
          })
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "acme-factory",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 1,
            active_run_ids: ["run-1"],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.35,
              free_mem_mb: 3000,
              healthy_streak: 4,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url === "/api/v1/retro") {
        return Promise.resolve(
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
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const { unmount: unmountCrew } = render(
      <CrewConfigPage principal={OPERATOR_PRINCIPAL} view="crew" />
    );

    expect(await screen.findByTestId("crew-role-card-planner")).toBeInTheDocument();
    expect(screen.getByTestId("crew-role-card-coder")).toBeInTheDocument();
    expect(screen.getByTestId("crew-role-card-reviewer")).toBeInTheDocument();
    expect(screen.getByTestId("crew-role-card-release")).toBeInTheDocument();
    expect(screen.getByTestId("crew-role-card-retro")).toBeInTheDocument();
    expect(await screen.findByTestId("crew-runtime-knobs")).toBeInTheDocument();
    expect(screen.queryByTestId("risk-policy-section")).not.toBeInTheDocument();
    unmountCrew();

    const { unmount: unmountRetro } = render(
      <RetroPage principal={OPERATOR_PRINCIPAL} />
    );
    expect(await screen.findByText(/No findings yet/i)).toBeInTheDocument();
    unmountRetro();

    const sampleRuns = [
      {
        id: "run-chart-1",
        issue_number: 12,
        issue_title: "Daily telemetry run",
        issue_url: "https://github.com/acme/demo/issues/12",
        branch: "factory/issue-12",
        status: "merged",
        current_step: "release",
        current_tier: 0,
        attempt_count: 1,
        risk_level: "low",
        risk_reasons: [],
        estimated_cost_usd: 2.5,
        created_at: new Date().toISOString(),
        updated_at: new Date().toISOString(),
      },
    ];

    render(<CapacityPage principal={OPERATOR_PRINCIPAL} runs={sampleRuns} />);
    expect(
      await screen.findByRole("img", { name: /Host load gauge 35%/i })
    ).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: /Runs per Day 30-day area chart/i })
    ).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: /Spend per Day 30-day area chart/i })
    ).toBeInTheDocument();
    expect(
      screen.getByLabelText(/1 of 2 sandbox slots in use/i)
    ).toBeInTheDocument();
  });

  it("RunDetailPage exposes Approve & Reject buttons on waiting_human gate", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/runs/run-gate-9") {
        return Promise.resolve(
          okJSON({
            run: {
              id: "run-gate-9",
              issue_number: 9,
              issue_title: "Approve migration",
              issue_url: "https://github.com/acme/demo/issues/9",
              branch: "factory/issue-9",
              status: "waiting_human",
              current_step: "spec",
              current_tier: 0,
              attempt_count: 1,
              risk_level: "high",
              risk_reasons: ["migration script"],
              created_at: "2026-11-24T10:00:00Z",
              updated_at: "2026-11-24T10:01:00Z",
            },
            steps: [],
            artifacts: [],
          })
        );
      }
      if (url === "/api/v1/runs/run-gate-9/events") {
        return Promise.resolve(okJSON({ run_id: "run-gate-9", events: [] }));
      }
      if (url === "/api/v1/runs/run-gate-9/answer" && init?.method === "POST") {
        return Promise.resolve(okJSON({ id: "run-gate-9", status: "queued" }));
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream([], true), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const { unmount: unmountRunDetail } = render(
      <RunDetailPage
        runId="run-gate-9"
        principal={OPERATOR_PRINCIPAL}
        onBack={vi.fn()}
      />
    );

    const card = await screen.findByTestId("human-decision-card");
    expect(within(card).getByRole("button", { name: /^Approve$/i })).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: /^Reject$/i })).toBeInTheDocument();

    fireEvent.click(within(card).getByRole("button", { name: /^Approve$/i }));
    await waitFor(() => {
      const answerCall = fetchSpy.mock.calls.find(
        ([u, i]) => u === "/api/v1/runs/run-gate-9/answer" && i?.method === "POST"
      );
      expect(answerCall).toBeDefined();
      expect(JSON.parse(String(answerCall?.[1]?.body))).toEqual({
        answer: "Approved — proceed.",
      });
    });

    unmountRunDetail();

    // Also check RetroPage trend sparkline renders in findings list
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/retro") {
        return Promise.resolve(
          okJSON({
            enabled: true,
            scan_cron: "0 2 * * *",
            pr_cron: "0 3 * * 1",
            core_repo: "Ali4mini/software-factory",
            max_prs_per_week: 3,
            prs_used_last_7d: 1,
            cap_remaining: 2,
            running: false,
            actions: [
              {
                id: "act-spark-1",
                pattern_hash: "sha256:spark99",
                occurrences: 5,
                action_type: "project_pr",
                target_url: "https://github.com/acme/demo/pull/77",
                created_at: "2026-11-24T03:00:00Z",
              },
            ],
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    render(<RetroPage principal={OPERATOR_PRINCIPAL} />);
    expect(
      await screen.findByRole("img", { name: /Occurrence trend for sha256:spark99/i })
    ).toBeInTheDocument();
    expect(screen.getByText("Findings This Month")).toBeInTheDocument();
    expect(screen.getByText("Fix PRs Opened")).toBeInTheDocument();
    expect(screen.getByText("Weekly Cap Remaining")).toBeInTheDocument();
  });

  it("AreaChart displays sub-dollar and zero peaks accurately instead of clamping to $1.00", () => {
    const { rerender } = render(
      <AreaChart
        title="Spend per Day"
        summaryValue="$0.00"
        series={[
          { date: "2026-11-23", label: "Nov 23", value: 0 },
          { date: "2026-11-24", label: "Nov 24", value: 0 },
        ]}
        valueFormatter={(v) => `$${v.toFixed(2)}`}
      />
    );

    expect(screen.getByText("peak $0.00")).toBeInTheDocument();
    expect(screen.queryByText("peak $1.00")).not.toBeInTheDocument();

    rerender(
      <AreaChart
        title="Spend per Day"
        summaryValue="$0.45"
        series={[
          { date: "2026-11-23", label: "Nov 23", value: 0.1 },
          { date: "2026-11-24", label: "Nov 24", value: 0.35 },
        ]}
        valueFormatter={(v) => `$${v.toFixed(2)}`}
      />
    );

    expect(screen.getByText("peak $0.35")).toBeInTheDocument();
    expect(screen.queryByText("peak $1.00")).not.toBeInTheDocument();
  });

  it("treats admin role consistently with operator across RunDetailPage, RetroPage, and CapacityPage while preserving null/viewer read-only", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/v1/runs/run-admin-1") {
        return Promise.resolve(
          okJSON({
            run: {
              id: "run-admin-1",
              issue_number: 77,
              issue_title: "Admin operator parity check",
              issue_url: "https://github.com/acme/demo/issues/77",
              branch: "factory/issue-77",
              status: "waiting_human",
              current_step: "spec",
              current_tier: 0,
              attempt_count: 1,
              risk_level: "low",
              risk_reasons: [],
              created_at: "2026-11-24T10:00:00Z",
              updated_at: "2026-11-24T10:01:00Z",
            },
            steps: [],
            artifacts: [],
          })
        );
      }
      if (url === "/api/v1/runs/run-admin-1/events") {
        return Promise.resolve(okJSON({ run_id: "run-admin-1", events: [] }));
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream([], true), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      if (url === "/api/v1/retro") {
        return Promise.resolve(
          okJSON({
            enabled: true,
            scan_cron: "0 2 * * *",
            pr_cron: "0 3 * * 1",
            core_repo: "Ali4mini/software-factory",
            max_prs_per_week: 3,
            prs_used_last_7d: 0,
            cap_remaining: 3,
            running: false,
            actions: [],
          })
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "acme-factory",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.25,
              free_mem_mb: 4096,
              healthy_streak: 3,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url === "/api/v1/knobs") {
        return Promise.resolve(
          okJSON({
            knobs: [
              {
                key: "concurrency",
                value: 2,
                default: 1,
                min: 1,
                max: 4,
                description: "Max concurrent run sandboxes",
              },
            ],
          })
        );
      }
      return Promise.resolve(new Response("{}", { status: 404 }));
    });

    const { rerender: rerenderDetail, unmount: unmountDetail } = render(
      <RunDetailPage
        runId="run-admin-1"
        principal={ADMIN_PRINCIPAL}
        onBack={vi.fn()}
      />
    );
    expect(
      await screen.findByRole("button", { name: /Cancel Run/i })
    ).toBeEnabled();
    expect(screen.getByRole("button", { name: /^Approve$/i })).toBeEnabled();

    rerenderDetail(
      <RunDetailPage runId="run-admin-1" principal={null} onBack={vi.fn()} />
    );
    expect(
      await screen.findByRole("button", { name: /Cancel Run/i })
    ).toBeDisabled();
    unmountDetail();

    const { rerender: rerenderRetro, unmount: unmountRetro } = render(
      <RetroPage principal={ADMIN_PRINCIPAL} />
    );
    expect(
      await screen.findByRole("button", { name: /Trigger Retro \(Apply\)/i })
    ).toBeEnabled();

    rerenderRetro(<RetroPage principal={HERMES_PRINCIPAL} />);
    expect(
      await screen.findByRole("button", { name: /Trigger Retro \(Apply\)/i })
    ).toBeDisabled();
    unmountRetro();

    const { rerender: rerenderCap } = render(
      <CapacityPage principal={ADMIN_PRINCIPAL} runs={[]} />
    );
    expect(
      await screen.findByRole("button", { name: /Pause Queue/i })
    ).toBeEnabled();

    rerenderCap(<CapacityPage principal={null} runs={[]} />);
    expect(
      await screen.findByRole("button", { name: /Pause Queue/i })
    ).toBeDisabled();
  });
});
