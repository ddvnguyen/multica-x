// @vitest-environment jsdom

import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../locales/en/common.json";
import enRuntimes from "../locales/en/runtimes.json";

const TEST_RESOURCES = { en: { common: enCommon, runtimes: enRuntimes } };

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

    expect(screen.getAllByText(/Resume within window/).length).toBeGreaterThan(0);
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
});