import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { RunsPage } from "../pages/RunsPage";
import { RunDetailPage } from "../pages/RunDetailPage";
import { CrewConfigPage } from "../pages/CrewConfigPage";
import { PluginsPage } from "../pages/PluginsPage";
import { RetroPage } from "../pages/RetroPage";
import { CapacityPage } from "../pages/CapacityPage";
import { Principal, setOperatorToken } from "../api/client";

const OPERATOR_PRINCIPAL: Principal = {
  actor_type: "human",
  actor_id: "alireza",
  role: "operator",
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

    // Artifacts viewer loads verify_log and allows switching to review_report
    expect(await screen.findByText(/PASS: go test \.\/\.\.\. \(14 passed\)/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /review_report/i }));
    expect(await screen.findByText(/Review OK: clean diff, 0 blockers/i)).toBeInTheDocument();

    // Live event log shows planner_waiting_human
    expect(screen.getByText("planner_waiting_human")).toBeInTheDocument();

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

    // Failed step has a direct Inspect failure button, and run_failed event has a direct View raw output link.
    expect(screen.getByRole("button", { name: /Inspect failure/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /View raw output \(art-raw-1\)/i })).toBeInTheDocument();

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
