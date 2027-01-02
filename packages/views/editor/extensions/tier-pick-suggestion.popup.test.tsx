import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import enEditor from "../../locales/en/editor.json";
import enMoct from "../../locales/en/moct.json";
import { TierPickList, type TierPickItem } from "./mmx/tier-pick-suggestion";

// The popup never needs a runtime list: rows fall back to the provider name
// and the raw model id, which is what these assertions describe.
vi.mock("@multica/core/runtimes", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/runtimes")>();
  return {
    ...actual,
    runtimeListOptions: () => ({
      queryKey: ["runtimes", "test"],
      queryFn: async () => [],
    }),
  };
});

// M-492: the `@agent#tier` picker used to render bare, transparent rows. The
// underlying issue activity bled through the list, so rows looked stacked and
// duplicated in the deployed UI. It must use the same floating-menu chrome as
// the other editor suggestion lists (see MentionList / SlashCommandList).
const ITEMS: TierPickItem[] = [
  { id: "auto", name: "", disabled: false, isAuto: true },
  { id: "tier-a", name: "fast", provider: "acme", model: "model-a", disabled: false },
  {
    id: "tier-b",
    name: "slow",
    provider: "acme",
    model: "model-b",
    disabled: true,
    disabledReason: "disabled",
  },
  {
    id: "tier-m",
    name: "manual",
    provider: "acme",
    model: "model-m",
    disabled: true,
    disabledReason: "owner_only",
  },
];

function renderList(items: TierPickItem[] = ITEMS, command = vi.fn()) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <I18nProvider locale="en" resources={{ en: { editor: enEditor, moct: enMoct } }}>
        <TierPickList items={items} command={command} />
      </I18nProvider>
    </QueryClientProvider>,
  );
  return command;
}

describe("TierPickList popup chrome (M-492)", () => {
  it("renders an opaque, bounded floating menu instead of transparent rows", () => {
    renderList();
    const listbox = screen.getByRole("listbox");

    expect(listbox).toHaveAttribute("data-mc", "editor-menu");
    expect(listbox).toHaveAttribute("data-kind", "tier");
    // Opaque surface + border + shadow keep page text from bleeding through.
    expect(listbox).toHaveClass("bg-popover", "border", "shadow-surface", "rounded-md");
    // One scroll container clamped to the floating-ui viewport budget.
    expect(listbox).toHaveClass("overflow-y-auto");
    expect(listbox.className).toContain(
      "max-h-[min(300px,var(--suggestion-available-height,300px))]",
    );
  });

  it("keeps enabled tiers selectable and flags disabled tiers", async () => {
    const user = userEvent.setup();
    const command = renderList();

    await user.click(screen.getByRole("option", { name: /#fast/ }));
    expect(command).toHaveBeenCalledWith(ITEMS[1]);
    expect(screen.getByRole("option", { name: /#slow/ })).toBeDisabled();
  });
});

// M-660: the first row is the resolver ("Auto"), and every tier row names the
// runtime and model a run would use.
describe("TierPickList rows (M-660)", () => {
  it("puts Auto first and picks it like any other row", async () => {
    const user = userEvent.setup();
    const command = renderList();
    const options = screen.getAllByRole("option");

    expect(options[0]).toHaveTextContent("Auto (resolver picks)");
    await user.click(options[0]!);
    expect(command).toHaveBeenCalledWith(ITEMS[0]);
  });

  it("renders the two-line M-957 row: tier label, then runtime icon + model", () => {
    renderList();
    const row = screen.getByRole("option", { name: /#fast/ });
    // Line 1 is the tier label, line 2 is the model that will run; the full
    // runtime name lives in the row tooltip.
    expect(row).toHaveTextContent("#fast");
    expect(row).toHaveTextContent("model-a");
    expect(row).toHaveAttribute("title", "Acme");
    expect(row.querySelector("svg")).not.toBeNull();
  });

  it("distinguishes a manual-only tier from a disabled one", () => {
    renderList();
    expect(screen.getByRole("option", { name: /#manual/ })).toHaveTextContent("Owner only");
    expect(screen.getByRole("option", { name: /#slow/ })).toHaveTextContent("Disabled");
  });
});
