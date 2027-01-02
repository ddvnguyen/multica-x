import type { ReactNode } from "react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "@multica/views/locales/en/common.json";
import enMoct from "@multica/views/locales/en/moct.json";
import { WorkspaceBootstrapError } from "./workspace-bootstrap-error";

const TEST_RESOURCES = {
  en: { common: enCommon, moct: enMoct },
};

const logout = vi.fn();

vi.mock("@multica/views/auth", () => ({
  useLogout: () => logout,
}));

function I18nWrapper({ children }: { children: ReactNode }) {
  return (
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      {children}
    </I18nProvider>
  );
}

describe("WorkspaceBootstrapError", () => {
  beforeEach(() => {
    logout.mockReset();
  });

  it("renders plain-language error copy and invokes onRetry", () => {
    const onRetry = vi.fn();
    render(<WorkspaceBootstrapError onRetry={onRetry} />, {
      wrapper: I18nWrapper,
    });

    expect(screen.getByText(/couldn't load your workspace/i)).toBeInTheDocument();
    const retryButton = screen.getByRole("button", { name: /^retry$/i });
    expect(retryButton).toBeEnabled();
    fireEvent.click(retryButton);
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("disables Retry and shows retrying state while fetching", () => {
    render(<WorkspaceBootstrapError onRetry={vi.fn()} isRetrying />, {
      wrapper: I18nWrapper,
    });

    const retryButton = screen.getByRole("button", { name: /retrying/i });
    expect(retryButton).toBeDisabled();
  });

  it("calls logout when clicking Sign out", () => {
    render(<WorkspaceBootstrapError onRetry={vi.fn()} />, {
      wrapper: I18nWrapper,
    });

    fireEvent.click(screen.getByRole("button", { name: /sign out/i }));
    expect(logout).toHaveBeenCalledTimes(1);
  });
});
