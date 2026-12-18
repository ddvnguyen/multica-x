// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import type { AgentTask } from "@multica/core/types";
import { TierStamp } from "./tier-stamp";

vi.mock("react-native", () => ({ View: "View" }));
vi.mock("nativewind", () => ({ useColorScheme: () => ({ colorScheme: "light" }) }));
vi.mock("@expo/vector-icons", () => ({ Ionicons: "Ionicons" }));
vi.mock("@/components/ui/text", () => ({ Text: "Text" }));
vi.mock("@/lib/utils", () => ({ cn: (...parts: (string | undefined)[]) => parts.filter(Boolean).join(" ") }));
// `@/lib/theme` pulls in expo-router (React Native at import time); only the
// muted-foreground token is read here.
vi.mock("@/lib/theme", () => ({
  THEME: { light: { mutedForeground: "#666" }, dark: { mutedForeground: "#aaa" } },
}));

/** Inspect props without pretending to render native UI. */
function render(task: Partial<AgentTask>) {
  return TierStamp({ task: task as AgentTask });
}

function textOf(node: unknown): string | undefined {
  const children = (node as { props?: { children?: unknown } })?.props?.children;
  return typeof children === "string" ? children : undefined;
}

describe("TierStamp", () => {
  it("renders the minimal tier label on one line (M-999)", () => {
    const tree = render({ tier_id: "t1", tier_name: "opus-fast", model_override: "claude-opus-5-5" });
    expect(textOf(tree?.props.children[1])).toBe("opus-fast");
  });

  it("labels the stamp for screen readers", () => {
    const tree = render({ tier_name: "go-beam" });
    expect(tree?.props.accessibilityLabel).toBe("go-beam");
  });

  it("keeps the parked state out of the label", () => {
    const tree = render({ tier_name: "go-beam", tier_parked: true });
    expect(textOf(tree?.props.children[1])).toBe("go-beam");
  });

  it("renders nothing for a plain-agent run", () => {
    expect(render({})).toBeNull();
  });
});
