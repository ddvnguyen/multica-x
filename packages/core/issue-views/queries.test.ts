import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../api";
import { issueViewEverywhereOptions } from "./queries";

const { listIssueViewsMock } = vi.hoisted(() => ({
  listIssueViewsMock: vi.fn(),
}));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return {
    ...actual,
    api: new Proxy(actual.api, {
      get(target, prop, receiver) {
        if (prop === "listIssueViews") return listIssueViewsMock;
        return Reflect.get(target, prop, receiver);
      },
    }),
  };
});

describe("issueViewEverywhereOptions", () => {
  afterEach(() => {
    listIssueViewsMock.mockReset();
  });

  const runQueryFn = (signal: AbortSignal) => {
    const opts = issueViewEverywhereOptions("ws-1");
    return (opts.queryFn as (ctx: { signal: AbortSignal }) => Promise<unknown>)({ signal });
  };

  it("falls back to workspace + my when scope_type=all returns 400", async () => {
    listIssueViewsMock
      .mockRejectedValueOnce(new ApiError("bad scope", 400, "Bad Request"))
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([]);

    const controller = new AbortController();
    await expect(runQueryFn(controller.signal)).resolves.toEqual([]);
    expect(listIssueViewsMock).toHaveBeenCalledTimes(3);
    expect(listIssueViewsMock).toHaveBeenNthCalledWith(1, { scope_type: "all" });
    expect(listIssueViewsMock).toHaveBeenNthCalledWith(2, { scope_type: "workspace" });
    expect(listIssueViewsMock).toHaveBeenNthCalledWith(3, { scope_type: "my" });
  });

  it("does not fall back when aborted or on non-400 errors", async () => {
    listIssueViewsMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new ApiError("not found", 404, "Not Found"));

    const active = new AbortController();
    await expect(runQueryFn(active.signal)).rejects.toThrow("Failed to fetch");

    const aborted = new AbortController();
    aborted.abort();
    await expect(runQueryFn(aborted.signal)).rejects.toThrow("not found");

    expect(listIssueViewsMock).toHaveBeenCalledTimes(2);
  });
});
