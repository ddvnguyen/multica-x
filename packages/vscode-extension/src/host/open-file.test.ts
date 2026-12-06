// @vitest-environment node
import * as vscode from "vscode";
import { describe, expect, it } from "vitest";
import { openFilePath, parseFileRef } from "./open-file";

import { __workspaceState } from "../../test/vscode";

describe("parseFileRef", () => {
  it("parses bare paths and line/column suffixes", () => {
    expect(parseFileRef("src/host/panels.ts")).toEqual({ path: "src/host/panels.ts", line: 1, column: 1 });
    expect(parseFileRef("src/host/panels.ts:42")).toEqual({ path: "src/host/panels.ts", line: 42, column: 1 });
    expect(parseFileRef("src/host/panels.ts:42:7")).toEqual({ path: "src/host/panels.ts", line: 42, column: 7 });
  });

  it("rejects empty refs and zero lines", () => {
    expect(parseFileRef("")).toBe(null);
    expect(parseFileRef("file.ts:0")).toBe(null);
    expect(parseFileRef("   ")).toBe(null);
  });

  it("keeps Windows drive paths intact", () => {
    expect(parseFileRef("C:/repo/file.ts:3")).toEqual({ path: "C:/repo/file.ts", line: 3, column: 1 });
  });
});

describe("openFilePath behavior", () => {
  it("shows an error for a missing file instead of an empty editor", async () => {
    const errors: string[] = [];
    const original = vscode.window.showErrorMessage;
    (vscode.window as Record<string, unknown>).showErrorMessage = (message: string) => {
      errors.push(message);
      return Promise.resolve(undefined);
    };
    __workspaceState.folders = [];
    __workspaceState.documents = {};
    try {
      await openFilePath("/nonexistent-m742/file.ts");
      expect(errors).toEqual(["No file at /nonexistent-m742/file.ts"]);
      expect(__workspaceState.shownDocuments).toEqual([]);
    } finally {
      (vscode.window as Record<string, unknown>).showErrorMessage = original;
    }
  });
});
