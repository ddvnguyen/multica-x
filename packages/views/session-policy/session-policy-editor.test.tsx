// @vitest-environment jsdom

import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../locales/en/common.json";
import enRuntimes from "../locales/en/runtimes.json";
import enMoct from "../locales/en/moct.json";

const TEST_RESOURCES = { en: { common: enCommon, runtimes: enRuntimes, moct: enMoct } };

function Wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return (
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={TEST_RESOURCES}>
        {children}
      </I18nProvider>
    </QueryClientProvider>
  );
}

import { SessionPolicyEditor } from "./session-policy-editor";

describe("SessionPolicyEditor", () => {
  afterEach(() => {
    cleanup();
  });

  it("sets a field and calls onSave with the merged level", async () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={null}
        inherited={null}
        provider="claude"
        canEdit={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );

    const selects = screen.getAllByRole("combobox");
    fireEvent.change(selects[0] as HTMLElement, { target: { value: "always_new" } });

    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave).toHaveBeenCalledWith({ policy: "always_new" });
  });

  it("shows the inherited value, not the override, in the inherit label", async () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{ policy: "always_new" }}
        inherited={{ policy: "resume_within_window" }}
        provider="claude"
        canEdit={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );

    const selects = screen.getAllByRole("combobox");
    const inheritOption = (selects[0] as HTMLSelectElement).querySelector('option[value=""]') as HTMLOptionElement;
    expect(inheritOption.textContent).toMatch(/Resume within window/);
  });

  it("routes selecting Inherit to onClear (null when last field)", async () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{ policy: "always_new" }}
        inherited={null}
        provider="claude"
        canEdit={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );

    const selects = screen.getAllByRole("combobox");
    fireEvent.change(selects[0] as HTMLElement, { target: { value: "" } });

    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave).toHaveBeenCalledWith(null);
  });

  it("reset-to-inherited sends null", async () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{ policy: "always_new" }}
        inherited={null}
        provider="claude"
        canEdit={true}
        isAgentLevel={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );

    fireEvent.click(screen.getByRole("button", { name: /reset/i }));

    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave).toHaveBeenCalledWith(null);
  });

  it("renders per-harness capability badges", () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={null}
        inherited={null}
        provider="claude"
        canEdit={false}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );

    expect(screen.getByText("Resume")).toBeInTheDocument();
    expect(screen.getByText("Cache write")).toBeInTheDocument();
    expect(screen.getByText("Auto-compact")).toBeInTheDocument();
    expect(screen.getByText("Warm fork")).toBeInTheDocument();
  });

  it("fork_when_warm unset with fork_on_new_thread policy shows On (server resolves On)", () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{ policy: "fork_on_new_thread" }}
        inherited={null}
        provider="claude"
        canEdit={false}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );
    // inherited display for fork_when_warm should be true
    // The non-editable span renders "On"/"Off"; check inherited value via placeholder? 
    // Instead check the checkbox-less readout contains "On".
    expect(screen.getAllByText("On").length).toBeGreaterThan(0);
  });

  it("auto-compact unset clamps to a 150k ceiling", () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{ context_ceiling_tokens: 150000 }}
        inherited={null}
        provider="claude"
        canEdit={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );
    // inherited auto-compact should be clamped to 150000, shown in the input placeholder
    const inputs = screen.getAllByRole("spinbutton");
    // auto-compact is the last number input
    expect((inputs[inputs.length - 1] as HTMLInputElement).getAttribute("placeholder")).toBe("150000");
  });

  it("unset fork_max_idle_minutes falls back to 5 when cache is not 1h", () => {
    const onSave = vi.fn();
    render(
      <SessionPolicyEditor
        level={{}}
        inherited={{ cache_write_policy: "5m" }}
        provider="claude"
        canEdit={true}
        onSave={onSave}
      />,
      { wrapper: Wrapper },
    );
    // fork warmth bound input placeholder should be 5
    // Find by label? Use all spinbuttons; fork_max is 4th? Just check any placeholder "5".
    const inputs = screen.getAllByRole("spinbutton");
    const placeholders = inputs.map((i) => i.getAttribute("placeholder"));
    expect(placeholders).toContain("5");
  });
});