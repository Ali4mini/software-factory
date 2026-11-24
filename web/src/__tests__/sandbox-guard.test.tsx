import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App } from "../App";
import { SandboxImageBanner } from "../components/SandboxImageBanner";
import { setOperatorToken } from "../api/client";

function okJSON(payload: unknown): Response {
  return new Response(JSON.stringify(payload), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Sandbox Image Guard Banner", () => {
  beforeEach(() => {
    setOperatorToken("op-alireza-token");
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("App displays actionable Sandbox image not built banner and builds on click", async () => {
    let built = false;
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = (init?.method ?? "GET").toUpperCase();

      if (url === "/api/v1/me") {
        return Promise.resolve(
          okJSON({ actor_type: "human", actor_id: "alireza", role: "operator" })
        );
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          okJSON({
            project: "komak",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.2,
              free_mem_mb: 4096,
              healthy_streak: 5,
              checked_at: "2026-11-24T12:00:00Z",
            },
          })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(okJSON({ runs: [] }));
      }
      if (url.startsWith("/api/v1/widgets")) {
        return Promise.resolve(okJSON({ widgets: [] }));
      }
      if (url === "/api/v1/sandbox/status") {
        return Promise.resolve(
          okJSON({
            configured: true,
            image: "factory-komak-sandbox:latest",
            ready: built,
            reason: built
              ? ""
              : 'sandbox image "factory-komak-sandbox:latest" is not built locally',
            can_build: true,
          })
        );
      }
      if (url === "/api/v1/sandbox/build" && method === "POST") {
        built = true;
        return Promise.resolve(
          new Response(
            JSON.stringify({
              configured: true,
              image: "factory-komak-sandbox:latest",
              ready: true,
              building: false,
              can_build: true,
            }),
            { status: 202, headers: { "Content-Type": "application/json" } }
          )
        );
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return new Promise<Response>(() => {
          // keep pending in test
        });
      }
      return Promise.resolve(okJSON({}));
    });

    render(<App />);

    const banner = await screen.findByTestId("sandbox-image-guard");
    expect(banner.textContent).toContain("Sandbox image not built");
    expect(banner.textContent).toContain("factory-komak-sandbox:latest");

    const buildBtn = screen.getByTestId("sandbox-build-now-btn");
    fireEvent.click(buildBtn);

    await waitFor(() => {
      expect(screen.queryByTestId("sandbox-image-guard")).toBeNull();
    });

    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/sandbox/build",
      expect.objectContaining({ method: "POST" })
    );
  });

  it("hides Build Now button for non-operator role and renders nothing when ready", () => {
    const { rerender } = render(
      <SandboxImageBanner
        status={{
          configured: true,
          image: "factory-komak-sandbox:latest",
          ready: false,
          reason: "not built locally",
          can_build: true,
        }}
        principal={{ actor_type: "agent", actor_id: "hermes:komak", role: "hermes" }}
        building={false}
        buildError={null}
        onBuildNow={() => {}}
      />
    );

    expect(screen.getByTestId("sandbox-image-guard")).toBeTruthy();
    expect(screen.queryByTestId("sandbox-build-now-btn")).toBeNull();

    rerender(
      <SandboxImageBanner
        status={{
          configured: true,
          image: "factory-komak-sandbox:latest",
          ready: true,
          can_build: true,
        }}
        principal={{ actor_type: "human", actor_id: "alireza", role: "operator" }}
        building={false}
        buildError={null}
        onBuildNow={() => {}}
      />
    );

    expect(screen.queryByTestId("sandbox-image-guard")).toBeNull();
  });
});
