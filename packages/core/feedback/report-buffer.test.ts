// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearReportBuffer,
  collectReportLogs,
  installReportBuffer,
} from "./report-buffer";
import { getApiRequestObserver, setApiRequestObserver } from "../api/request-observer";

describe("report log buffer", () => {
  beforeEach(() => {
    clearReportBuffer();
    setApiRequestObserver(null);
  });

  afterEach(() => {
    clearReportBuffer();
    setApiRequestObserver(null);
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("records console errors and warns with redacted messages", () => {
    const stop = installReportBuffer();
    console.error("load failed: token=secret-value-here", { code: 500 });
    console.warn("slow route", "/issues?token=abc123");
    stop();

    const { errors } = collectReportLogs();
    expect(errors).toHaveLength(2);
    expect(errors[0]!.source).toBe("console.error");
    expect(errors[0]!.message).toContain("load failed:");
    expect(errors[1]!.source).toBe("console.warn");
  });

  it("redacts long opaque tokens from messages", () => {
    const stop = installReportBuffer();
    console.error("request failed with abcdefghijklmnopqrstuvwxyz1234");
    stop();

    const { errors } = collectReportLogs();
    expect(errors).toHaveLength(1);
    expect(errors[0]!.message).not.toContain("abcdefghijklmnopqrstuvwxyz1234");
    expect(errors[0]!.message).toContain("[redacted]");
  });

  it("caps the buffer at the most recent entries", () => {
    const stop = installReportBuffer();
    for (let i = 0; i < 60; i++) console.error(`boom ${i}`);
    stop();

    const { errors } = collectReportLogs();
    expect(errors).toHaveLength(50);
    expect(errors[49]!.message).toContain("boom 59");
  });

  it("records API calls with redacted paths", () => {
    const stop = installReportBuffer();
    const observer = getApiRequestObserver();
    expect(observer).not.toBeNull();
    observer!.onStart({ requestId: "r1", method: "GET", path: "/api/issues?token=secret123", body: null });
    observer!.onEnd({ requestId: "r1", status: 200, error: null });
    stop();

    const logs = collectReportLogs();
    expect(logs.api).toHaveLength(1);
    expect(logs.api[0]!.method).toBe("GET");
    expect(logs.api[0]!.status).toBe(200);
    expect(logs.api[0]!.path).not.toContain("secret123");
  });

  it("is a no-op outside the browser", () => {
    vi.stubGlobal("window", undefined);
    expect(() => installReportBuffer()).not.toThrow();
  });
});
