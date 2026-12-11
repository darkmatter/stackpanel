import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AgentEndpointProvider } from "@/lib/agent-endpoint";
import { AgentProvider, useAgentContext } from "@/lib/agent-provider";
import { useSetupProgress } from "@/lib/use-setup-progress";
import { StudioPanelsProvider } from "../shared/use-studio-panels";
import { SetupWizard } from "./setup-wizard";

const paired = `header.${btoa(JSON.stringify({ agent_id: "paired", exp: 4_070_908_800 })).replace(/=+$/, "")}.signature`;
const credential = { origin: "http://localhost:9876", token: paired };

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

vi.mock("@connectrpc/connect-web", async () => {
  // Vitest hoists vi.mock factories above static imports.
  const { createRouterTransport } = await import("@connectrpc/connect");
  const { ProjectService } = await import("@stackpanel/proto/agent/v1/project");
  return {
    createConnectTransport: () =>
      createRouterTransport((router) => {
        router.rpc(ProjectService.method.listProjects, () => ({
          projects: [],
          defaultProjectId: "",
        }));
      }),
  };
});

describe("SetupWizard without a selected project", () => {
  const requestedPaths: string[] = [];

  beforeEach(() => {
    sessionStorage.clear();
    requestedPaths.length = 0;
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url).pathname;
      requestedPaths.push(path);
      switch (path) {
        case "/health":
          return Response.json({ status: "ok", agent_id: "paired", has_project: false });
        case "/api/auth/validate":
          return Response.json({ success: true, data: { valid: true } });
        default:
          return Response.json(
            {
              success: true,
              data: {
                error: "no_project",
                message: "No project is currently open.",
              },
            },
            { status: 428 },
          );
      }
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders without crashing and skips project-scoped REST requests", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <AgentEndpointProvider>
          <AgentProvider credential={credential}>
            <StudioPanelsProvider>
              <SetupWizard />
            </StudioPanelsProvider>
          </AgentProvider>
        </AgentEndpointProvider>
      </QueryClientProvider>,
    );

    expect(
      await screen.findByText("Select or open a project to load project setup steps."),
    ).toBeTruthy();

    const projectScoped = requestedPaths.filter(
      (path) => path !== "/health" && path !== "/api/auth/validate",
    );
    expect(projectScoped).toEqual([]);
  });

  it("does not fire project-scoped requests from useSetupProgress when no project is selected", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(
      () => ({
        progress: useSetupProgress(),
        isConnected: useAgentContext().isConnected,
      }),
      {
        wrapper: ({ children }) => (
          <QueryClientProvider client={queryClient}>
            <AgentProvider credential={credential}>{children}</AgentProvider>
          </QueryClientProvider>
        ),
      },
    );

    await waitFor(() => {
      expect(result.current.isConnected).toBe(true);
      expect(result.current.progress?.steps[0]?.status).toBe("complete");
    });
    expect(requestedPaths).toContain("/api/auth/validate");
    const projectScoped = requestedPaths.filter(
      (path) => path !== "/health" && path !== "/api/auth/validate",
    );
    expect(projectScoped).toEqual([]);
  });
});
