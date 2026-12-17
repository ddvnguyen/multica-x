import { setApiInstance } from "@multica/core/api";
import type { ApiClient } from "@multica/core/api";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { OwnerPresenceReporter } from "../src/client/owner-presence-reporter";
import { getOwnerPresence, setOwnerPresence } from "../src/client/owner-presence-store";

function stubPresence(body: unknown) {
  const request = vi.fn(async (_path: string) => body);
  setApiInstance({ request } as unknown as ApiClient);
  return request;
}

function renderReporter(workspaceId: string, client = new QueryClient()) {
  return render(
    <QueryClientProvider client={client}>
      <OwnerPresenceReporter workspaceId={workspaceId} />
    </QueryClientProvider>,
  );
}

describe("OwnerPresenceReporter", () => {
  beforeEach(() => setOwnerPresence(undefined));
  afterEach(() => {
    setOwnerPresence(undefined);
    vi.clearAllMocks();
  });

  it("pushes the MOCT read into the rail store through the proxy path", async () => {
    const request = stubPresence({
      state: "online",
      since: "2026-12-16T16:21:21.588Z",
      surfaces: ["dsh-plugin"],
    });

    renderReporter("ws-1");

    await waitFor(() => expect(getOwnerPresence().state).toBe("online"));
    expect(request).toHaveBeenCalledWith("/api/workspaces/ws-1/moct/team/v1/presence");
    expect(getOwnerPresence().surfaces).toEqual(["dsh-plugin"]);
  });

  it("keeps the neutral state when the read fails", async () => {
    const request = vi.fn(async () => {
      throw new Error("moct down");
    });
    setApiInstance({ request } as unknown as ApiClient);

    renderReporter("ws-1");

    await waitFor(() => expect(request).toHaveBeenCalled());
    expect(getOwnerPresence().state).toBe("unknown");
  });
});
