// @vitest-environment node
import { describe, expect, it } from "vitest";
import { createIslandStorage } from "../src/client/storage";
import {
  WORKSPACE_SCOPE_KEY,
  readWorkspaceScope,
  writeWorkspaceScope,
} from "../src/client/workspace-scope";

function memoryBacking() {
  const values = new Map<string, string>();
  return {
    values,
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
    removeItem: (key: string) => values.delete(key),
    key: (index: number) => [...values.keys()][index] ?? null,
    get length() {
      return values.size;
    },
  };
}

describe("island workspace scope (M-1035)", () => {
  it("round-trips the active slug under the namespaced key", () => {
    const backing = memoryBacking();
    const storage = createIslandStorage(backing as never);
    writeWorkspaceScope(storage, "demo");
    expect(backing.values.get(`multica.dsh.${WORKSPACE_SCOPE_KEY}`)).toBe("demo");
    expect(readWorkspaceScope(storage)).toBe("demo");
  });

  it("clears the key for a blank slug and ignores it on read", () => {
    const storage = createIslandStorage(memoryBacking() as never);
    writeWorkspaceScope(storage, "demo");
    writeWorkspaceScope(storage, null);
    expect(readWorkspaceScope(storage)).toBeNull();
  });
});
