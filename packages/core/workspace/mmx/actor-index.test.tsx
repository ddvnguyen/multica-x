/**
 * @vitest-environment jsdom
 */
import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { setApiInstance } from "../../api";
import type { ApiClient } from "../../api/client";
import { buildActorNameResolver, useActorName } from "../hooks";
import { workspaceKeys } from "../queries";
import { byId, byUserId } from "./actor-index";

vi.mock("../../hooks", () => ({ useWorkspaceId: () => "ws-1" }));

describe("actor directory index", () => {
  it("returns one index per array reference and rebuilds for a new one", () => {
    const agents = [{ id: "a1", name: "Walt" }];
    expect(byId(agents)).toBe(byId(agents));
    expect(byId([...agents])).not.toBe(byId(agents));
    expect(byUserId([{ user_id: "u1" }]).has("u1")).toBe(true);
  });

  it("scans each directory once across consumers and resolvers", () => {
    let reads = 0;
    const members = [
      {
        get user_id() {
          reads += 1;
          return "u1";
        },
        name: "Ada",
        avatar_url: null,
      },
    ];
    const qc = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity, structuralSharing: false },
      },
    });
    setApiInstance({
      listAgents: () => new Promise<never>(() => {}),
      listSquads: () => new Promise<never>(() => {}),
    } as unknown as ApiClient);
    qc.setQueryData(workspaceKeys.members("ws-1"), members);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: qc }, children);

    const first = renderHook(() => useActorName(), { wrapper }).result.current;
    const second = renderHook(() => useActorName(), { wrapper }).result.current;
    const resolve = buildActorNameResolver({ members, agents: [], squads: [] });

    expect(first.getMemberName("u1")).toBe("Ada");
    expect(second.getActorName("member", "u1")).toBe("Ada");
    expect(second.hasActor("member", "u1")).toBe(true);
    expect(second.hasActor("member", "gone")).toBe(false);
    expect(resolve("member", "u1")).toBe("Ada");
    expect(reads).toBe(1);

    // Unloaded directories stay "unknown", not "missing".
    expect(first.hasActor("agent", "a1")).toBeUndefined();
    expect(first.hasActor("plugin", "p1")).toBeUndefined();
    expect(first.getAgentName("a1")).toBe("Unknown Agent");
    qc.clear();
  });
});
