// @vitest-environment node
/**
 * Trusted A2UI envelope + catalog tests (M-883, Slice 2).
 *
 * DOM-free: validates the wire envelope and the catalog composition without
 * rendering. Rendering lives in `a2ui-block.test.tsx` (jsdom).
 */
import { describe, expect, it } from "vitest";
import { MessageProcessor, STRICT_VALIDATION } from "@a2ui/web_core";
import { trustedA2uiCatalog } from "./catalog";
import {
  A2UI_ACTION_NAME_RE,
  TRUSTED_A2UI_CATALOG_ID,
  TRUSTED_A2UI_COMPONENTS,
  formatA2uiUserAction,
  isTrustedA2uiComponent,
  validateA2uiPayload,
} from "./schema";

const SURFACE_ID = "test-surface";

function validBody(): string {
  return JSON.stringify({
    version: "1.0",
    messages: [
      {
        version: "1.0",
        createSurface: {
          surfaceId: SURFACE_ID,
          catalogId: TRUSTED_A2UI_CATALOG_ID,
        },
      },
      {
        version: "1.0",
        updateComponents: {
          surfaceId: SURFACE_ID,
          components: [
            {
              id: "root",
              component: "Column",
              children: ["greeting", "proof"],
            },
            { id: "greeting", component: "Text", text: "hello a2ui" },
            {
              id: "proof",
              component: "AcEvidenceReport",
              items: [
                {
                  id: "AC1",
                  status: "passed",
                  command: "pnpm test",
                  output: "12 passed",
                },
              ],
            },
          ],
        },
      },
      {
        version: "1.0",
        updateDataModel: {
          surfaceId: SURFACE_ID,
          path: "/",
          value: {},
        },
      },
    ],
  });
}

describe("validateA2uiPayload", () => {
  it("accepts a valid trusted payload", () => {
    const result = validateA2uiPayload(validBody());
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.payload.messages).toHaveLength(3);
      expect(result.payload.catalogId).toBe(TRUSTED_A2UI_CATALOG_ID);
    }
  });

  it("accepts a bare message array", () => {
    const parsed = JSON.parse(validBody()) as {
      messages: unknown[];
    };
    const result = validateA2uiPayload(JSON.stringify(parsed.messages));
    expect(result.ok).toBe(true);
  });

  it("rejects non-JSON", () => {
    const result = validateA2uiPayload("```not json");
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.diagnosis.code).toBe("not-json");
  });

  it("rejects an unsupported version", () => {
    const result = validateA2uiPayload(
      JSON.stringify({ version: "0.9", messages: [] }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.diagnosis.code).toBe("unsupported-version");
  });

  it("rejects an empty message list", () => {
    const result = validateA2uiPayload(
      JSON.stringify({ version: "1.0", messages: [] }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.diagnosis.code).toBe("empty-messages");
  });

  it("rejects unknown message types", () => {
    const result = validateA2uiPayload(
      JSON.stringify({ version: "1.0", messages: [{ doAnything: {} }] }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok)
      expect(result.diagnosis.code).toBe("unknown-message-type");
  });

  it("rejects uncatalogued components", () => {
    for (const component of ["script", "iframe", "Modal", "UnknownWidget"]) {
      const parsed = JSON.parse(validBody()) as {
        messages: { updateComponents?: { components: { component: string }[] } }[];
      };
      const update = parsed.messages[1]?.updateComponents;
      if (update) update.components[1] = { component } as never;
      const result = validateA2uiPayload(JSON.stringify(parsed));
      expect(result.ok).toBe(false);
      if (!result.ok) {
        expect(result.diagnosis.code).toBe("untrusted-component");
        expect(result.diagnosis.message).toContain(component);
      }
    }
  });

  it("rejects a missing envelope", () => {
    const result = validateA2uiPayload(JSON.stringify({ version: "1.0" }));
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.diagnosis.code).toBe("missing-messages");
  });

  it("rejects an untrusted top-level catalogId", () => {
    const result = validateA2uiPayload(
      JSON.stringify({
        version: "1.0",
        catalogId: "https://evil.example/catalogs/a2ui.json",
        messages: JSON.parse(validBody()).messages,
      }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.diagnosis.code).toBe("untrusted-catalog");
      expect(result.diagnosis.message).toContain("evil.example");
    }
  });

  it("rejects an untrusted createSurface.catalogId inside messages", () => {
    const result = validateA2uiPayload(
      JSON.stringify({
        version: "1.0",
        messages: [
          {
            version: "1.0",
            createSurface: {
              surfaceId: SURFACE_ID,
              catalogId: "https://evil.example/catalogs/a2ui.json",
            },
          },
        ],
      }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.diagnosis.code).toBe("untrusted-catalog");
      expect(result.diagnosis.message).toContain("evil.example");
    }
  });
});

describe("isTrustedA2uiComponent", () => {
  it("trusts the v1 catalog and nothing else", () => {
    for (const name of TRUSTED_A2UI_COMPONENTS) {
      expect(isTrustedA2uiComponent(name)).toBe(true);
    }
    for (const name of ["Iframe", "Modal", "script", "Column "] as const) {
      expect(isTrustedA2uiComponent(name)).toBe(false);
    }
  });
});

describe("trustedA2uiCatalog", () => {
  it("registers under the trusted id with zero functions", () => {
    expect(trustedA2uiCatalog.id).toBe(TRUSTED_A2UI_CATALOG_ID);
    expect([...trustedA2uiCatalog.components.keys()].sort()).toEqual(
      [...TRUSTED_A2UI_COMPONENTS].sort(),
    );
    expect(trustedA2uiCatalog.functions.size).toBe(0);
  });

  it("processes a valid payload with no errors (custom zod-v3 interop)", () => {
    const validated = validateA2uiPayload(validBody());
    expect(validated.ok).toBe(true);
    if (!validated.ok) return;
    const processor = new MessageProcessor([trustedA2uiCatalog], undefined, {
      version: "1.0",
      validationConfig: STRICT_VALIDATION,
    });
    try {
      const errors = processor.processMessagesWithErrors(
        validated.payload.messages,
      );
      expect(errors).toEqual([]);
      const surface = processor.getSurface(SURFACE_ID);
      expect(surface).toBeDefined();
      expect(surface?.componentsModel).toBeDefined();
    } finally {
      processor.dispose();
    }
  });

  it("reports errors for an uncatalogued component at the processor level", () => {
    const processor = new MessageProcessor([trustedA2uiCatalog], undefined, {
      version: "1.0",
      validationConfig: STRICT_VALIDATION,
    });
    try {
      const errors = processor.processMessagesWithErrors([
        {
          version: "1.0",
          createSurface: {
            surfaceId: SURFACE_ID,
            catalogId: TRUSTED_A2UI_CATALOG_ID,
          },
        },
        {
          version: "1.0",
          updateComponents: {
            surfaceId: SURFACE_ID,
            components: [{ id: "root", component: "Button" }],
          },
        },
      ]);
      expect(errors.length).toBeGreaterThan(0);
    } finally {
      processor.dispose();
    }
  });
});


function interactiveBody(action: unknown, component = "Button"): string {
  return JSON.stringify({
    version: "1.0",
    messages: [
      { version: "1.0", createSurface: { surfaceId: SURFACE_ID } },
      {
        version: "1.0",
        updateComponents: {
          surfaceId: SURFACE_ID,
          components: [
            { id: "root", component: "Column", children: ["control"] },
            {
              id: "control",
              component,
              label: "Run",
              action,
            },
          ],
        },
      },
    ],
  });
}

describe("interactive action shape validation (M-885)", () => {
  it("accepts a valid event action on a trusted interactive component", () => {
    const result = validateA2uiPayload(
      interactiveBody({
        event: { name: "submit", context: { ticket: "M-885" } },
      }),
    );
    expect(result.ok).toBe(true);
  });

  it("accepts any safe event name (no host allow-list in the schema)", () => {
    for (const name of ["answer-ask", "open-issue", "custom.action:1", "x_y"]) {
      const result = validateA2uiPayload(
        interactiveBody({ event: { name } }),
      );
      expect(result.ok).toBe(true);
    }
  });

  it("rejects functionCall actions outright", () => {
    const result = validateA2uiPayload(
      interactiveBody({
        functionCall: { call: "callAgentFunction", args: {} },
      }),
    );
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.diagnosis.code).toBe("untrusted-action");
      expect(result.diagnosis.message).toContain("functionCall");
    }
  });

  it("rejects unsafe event names", () => {
    for (const name of ["", "has space", "<script>", "a/b", "a\nb"]) {
      const result = validateA2uiPayload(
        interactiveBody({ event: { name } }),
      );
      expect(result.ok).toBe(false);
      if (!result.ok) expect(result.diagnosis.code).toBe("untrusted-action");
    }
  });

  it("rejects missing/ill-shaped event actions", () => {
    for (const action of [
      null,
      "submit",
      {},
      { event: null },
      { event: {} },
      { event: { name: "ok", context: [] } },
      { event: { name: "ok", userMessage: 42 } },
    ]) {
      const result = validateA2uiPayload(interactiveBody(action));
      expect(result.ok).toBe(false);
      if (!result.ok) expect(result.diagnosis.code).toBe("untrusted-action");
    }
  });
});

describe("formatA2uiUserAction", () => {
  it("renders the canonical marker + JSON payload", () => {
    const action = {
      name: "submit",
      surfaceId: "s1",
      sourceComponentId: "btn",
      timestamp: "2026-12-24T00:00:00.000Z",
      context: { ticket: "M-885" },
    };
    expect(formatA2uiUserAction(action)).toBe(
      `a2ui:userAction ${JSON.stringify(action)}`,
    );
    expect(A2UI_ACTION_NAME_RE.test(action.name)).toBe(true);
  });
});
