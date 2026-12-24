// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { toast } from "sonner";
import type { AgentRuntime } from "@multica/core/types";
import { I18nProvider } from "@multica/core/i18n/react";
import enRuntimes from "../../locales/en/runtimes.json";
import enMoct from "../../locales/en/moct.json";
import { MachineRuntimeLimitField } from "./machine-runtime-limit-field";

const h = vi.hoisted(() => ({
  enabled: true,
  get: vi.fn(),
  update: vi.fn(),
}));

vi.mock("@multica/core/config", () => ({
  useFeatureEnabled: () => h.enabled,
}));

vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: {
    request: (path: string, init?: { method?: string; body?: string }) => {
      const runtimeId = path.split("/")[3] ?? "";
      if (init?.method === "PATCH") {
        const body = JSON.parse(init.body ?? "{}") as { max_concurrent: number | null };
        return h.update(runtimeId, body.max_concurrent);
      }
      return h.get(runtimeId);
    },
  },
}));

vi.mock("sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));

function makeRuntime(overrides: Partial<AgentRuntime> = {}): AgentRuntime {
  return {
    id: "rt-1",
    workspace_id: "ws-1",
    daemon_id: "daemon-1",
    name: "Claude",
    runtime_mode: "local",
    provider: "claude",
    launch_header: "",
    status: "online",
    device_info: "",
    metadata: {},
    owner_id: "user-me",
    visibility: "private",
    shared_with: [],
    max_concurrent_tasks: null,
    last_seen_at: null,
    created_at: "",
    updated_at: "",
    ...overrides,
  };
}

const SIGNAL = {
  runtime_key: "provider:claude",
  daemon_id: "daemon-1",
  max_concurrent: 2,
  shared: true,
  workspaces: 2,
  supported: true,
};

function renderField(runtime: AgentRuntime = makeRuntime(), canEdit = true) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <I18nProvider locale="en" resources={{ en: { runtimes: enRuntimes, moct: enMoct } }}>
      <QueryClientProvider client={qc}>
        <MachineRuntimeLimitField runtime={runtime} canEdit={canEdit} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

describe("MachineRuntimeLimitField", () => {
  beforeEach(() => {
    h.enabled = true;
    h.get.mockReset().mockResolvedValue(SIGNAL);
    h.update.mockReset();
    vi.mocked(toast.error).mockClear();
    vi.mocked(toast.success).mockClear();
  });

  it("saves the machine limit and clears it when emptied", async () => {
    h.update.mockImplementation(async (_runtimeId: string, next: number | null) => ({
      ...SIGNAL,
      max_concurrent: next,
    }));
    renderField();
    const input = await screen.findByLabelText("Machine concurrency");
    expect(input).toHaveValue(2);
    expect(screen.getByText("Shared with 2 workspaces on this machine.")).toBeTruthy();

    fireEvent.change(input, { target: { value: "3" } });
    fireEvent.blur(input);
    await waitFor(() => expect(h.update).toHaveBeenCalledWith("rt-1", 3));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Machine concurrency updated"));

    fireEvent.change(input, { target: { value: "" } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(h.update).toHaveBeenLastCalledWith("rt-1", null));
  });

  it("reverts an out-of-range draft without saving", async () => {
    renderField();
    const input = (await screen.findByLabelText("Machine concurrency")) as HTMLInputElement;
    fireEvent.change(input, { target: { value: "99" } });
    fireEvent.blur(input);
    expect(h.update).not.toHaveBeenCalled();
    expect(input.value).toBe("2");
  });

  it("shows a read-only value without an input", async () => {
    renderField(makeRuntime(), false);
    expect(await screen.findByText("2")).toBeTruthy();
    expect(screen.queryByLabelText("Machine concurrency")).toBeNull();
  });

  it("stays hidden when the feature flag is off or the runtime is cloud", async () => {
    h.enabled = false;
    const first = renderField();
    expect(screen.queryByText("Machine concurrency")).toBeNull();
    expect(h.get).not.toHaveBeenCalled();
    first.unmount();

    h.enabled = true;
    renderField(makeRuntime({ daemon_id: null, runtime_mode: "cloud" }));
    expect(screen.queryByText("Machine concurrency")).toBeNull();
    expect(h.get).not.toHaveBeenCalled();
  });
});
