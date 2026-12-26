/**
 * M-883 A2UI surface harness.
 *
 * One page, two renderings of the same populated trusted payload:
 *
 * - `?mode=reference` puts the fork's CSS in the document (how upstream MMX
 *   web serves it).
 * - `?mode=island` builds the plugin boundary — host, shadow root, rewritten
 *   sheet, document-level property shim — the way `mountIsland` does.
 *
 * `?theme=dark` follows the shell's theme like `mountIsland` does (class on
 * the surface in island mode, on the document in reference mode). The spec
 * (`../a2ui-parity.spec.ts`) asserts the same surface content in both modes
 * and captures >=1300px light/dark screenshots.
 */
import { StrictMode, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  A2uiActionProvider,
  A2uiBlock,
  type A2uiUserAction,
} from "@multica/views/rich-content/a2ui";
import islandCss from "../../src/client/island.css?inline";
import {
  ISLAND_PROPERTY_RULES,
  createPopupSeat,
  shadowAppearanceCss,
} from "../../src/client/popup-seat";
import { installPropertyRules } from "../../src/client/property-shim";

type Mode = "reference" | "island";

const params = new URLSearchParams(window.location.search);
const mode: Mode = params.get("mode") === "island" ? "island" : "reference";
const dark = params.get("theme") === "dark";

function stage(): HTMLElement {
  const element = document.getElementById("stage");
  if (element === null) throw new Error("a2ui stage is missing");
  return element;
}

/**
 * Populated v1 trusted payload: every display component plus the mandatory
 * `ac-evidence-report` surface. Static data only — no bindings, no functions.
 */
const POPULATED_A2UI_BODY = JSON.stringify({
  version: "1.0",
  messages: [
    {
      version: "1.0",
      createSurface: { surfaceId: "m-883-demo" },
    },
    {
      version: "1.0",
      updateComponents: {
        surfaceId: "m-883-demo",
        components: [
          {
            id: "root",
            component: "Column",
            children: [
              "intro",
              "metrics",
              "badges",
              "dataTable",
              "diffSummary",
              "tabs",
              "evidence",
              "interactive",
              "probe",
            ],
          },
          {
            id: "intro",
            component: "Text",
            text: "M-883 trusted A2UI surface",
          },
          {
            id: "metrics",
            component: "Row",
            children: ["metricTests", "metricSuites"],
          },
          {
            id: "metricTests",
            component: "Metric",
            label: "unit tests",
            value: "17 passed",
          },
          {
            id: "metricSuites",
            component: "Metric",
            label: "suites",
            value: "2 green",
            delta: "a2ui-catalog, a2ui-block",
          },
          {
            id: "badges",
            component: "Row",
            children: ["badgeSlice", "badgeDone"],
          },
          { id: "badgeSlice", component: "Badge", text: "Slice 2" },
          {
            id: "badgeDone",
            component: "Badge",
            text: "display-only",
            variant: "success",
          },
          {
            id: "dataTable",
            component: "DataTable",
            columns: ["check", "result"],
            rows: [
              ["catalog tests", "17 passed"],
              ["parity tests", "6 added"],
            ],
          },
          {
            id: "diffSummary",
            component: "DiffSummary",
            filesChanged: 11,
            added: 420,
            removed: 18,
            files: ["packages/views/rich-content/a2ui/catalog.tsx"],
          },
          {
            id: "tabs",
            component: "Tabs",
            tabs: [
              { title: "Notes", child: "tabNotes" },
              { title: "Risks", child: "tabRisks" },
            ],
          },
          {
            id: "tabNotes",
            component: "Text",
            text: "Strict validation is the second enforcement layer.",
          },
          {
            id: "tabRisks",
            component: "Text",
            text: "Pinned browser missing on this host; override documented.",
          },
          {
            id: "interactive",
            component: "Column",
            children: ["runBtn", "noteField", "askForm"],
          },
          {
            id: "runBtn",
            component: "Button",
            label: "Run AC check",
            variant: "primary",
            action: {
              event: { name: "submit", context: { ticket: "M-885" } },
            },
          },
          {
            id: "noteField",
            component: "TextField",
            label: "Run note",
            value: "re-check AC2",
          },
          {
            id: "askForm",
            component: "Form",
            child: "askBody",
            submitLabel: "Send answer",
            action: {
              event: { name: "answer-ask", context: { card: "ask-1" } },
            },
          },
          {
            id: "askBody",
            component: "Checkbox",
            label: "Confirm evidence attached",
            value: true,
          },
          {
            id: "probe",
            component: "Text",
            text: "Action probe ready",
          },
          {
            id: "evidence",
            component: "AcEvidenceReport",
            title: "M-883 acceptance evidence",
            items: [
              {
                id: "AC1",
                status: "passed",
                command: "pnpm --filter @multica/views test",
                output: "catalog + block suites green",
              },
              {
                id: "AC2",
                status: "passed",
                command: "rich-content-parity",
                output: "A2UI parity across surfaces",
              },
              {
                id: "AC4",
                status: "partial",
                command: "bun scripts/playwright-engine.smoke.mjs",
                output: "chromium live, obscura live",
              },
            ],
          },
        ],
      },
    },
  ],
});

function mountTarget(): HTMLElement {
  if (mode === "reference") {
    const style = document.createElement("style");
    style.dataset.a2uiHarnessStyles = "";
    style.textContent = islandCss;
    document.head.append(style);
    if (dark) document.documentElement.classList.add("dark");
    const root = document.createElement("div");
    root.dataset.a2uiHarnessRoot = "";
    stage().append(root);
    return root;
  }

  installPropertyRules(document, ISLAND_PROPERTY_RULES);
  const host = document.createElement("div");
  host.dataset.a2uiHarnessIsland = "";
  stage().append(host);
  const shadow = host.attachShadow({ mode: "open" });
  const style = document.createElement("style");
  style.dataset.multicaStyles = "";
  // Same rewrite as `mountIsland` / `ISLAND_CSS`: `:root` tokens become
  // `:host(...)` so light-mode design tokens land inside the shadow tree.
  style.textContent = shadowAppearanceCss(islandCss);
  const surface = document.createElement("div");
  surface.className = "multica-island-surface";
  if (dark) {
    host.classList.add("dark");
    surface.classList.add("dark");
  }
  const root = document.createElement("div");
  root.className = "multica-island-root";
  root.dataset.a2uiHarnessRoot = "";
  surface.append(root);
  shadow.append(style, surface);
  // Seat parity with mountIsland (no overlays in v1, but the seat must exist
  // for popup-seat parity if interactive components arrive in Slice 3).
  createPopupSeat(document);
  return root;
}

function HarnessApp() {
  const [actions, setActions] = useState<A2uiUserAction[]>([]);
  return (
    <A2uiActionProvider
      onAction={(action) => setActions((previous) => [...previous, action])}
    >
      <div data-testid="a2ui-harness-surface">
        <A2uiBlock body={POPULATED_A2UI_BODY} />
      </div>
      <pre data-testid="a2ui-action-log" className="whitespace-pre-wrap break-all">
        {JSON.stringify(actions)}
      </pre>
    </A2uiActionProvider>
  );
}

createRoot(mountTarget()).render(
  <StrictMode>
    <HarnessApp />
  </StrictMode>,
);
