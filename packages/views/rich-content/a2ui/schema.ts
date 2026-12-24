/**
 * Wire-format envelope for fenced ```a2ui blocks (M-883, Slice 2; M-884/M-885
 * interactive `userAction`).
 *
 * Agents author declarative A2UI JSON inside a CLOSED fence; this module
 * validates the envelope BEFORE anything reaches the MessageProcessor, so a
 * malformed or uncatalogued payload degrades to a readable source view with
 * an inline diagnostic instead of crashing the surface.
 *
 * Interactive actions are shape-validated here (`event` with a safe name and
 * plain context; `functionCall` is rejected) and aligned with DSH
 * `client-ui-a2ui` (`A2uiUserAction` / `formatA2uiUserAction`). Which action
 * names cause side effects is decided by the host handler, not this schema.
 *
 * Agent payload note: component `id`s must be valid UAX #31 identifiers
 * (letters, digits, `_`, `$` — no hyphens, no spaces). Strict validation
 * rejects anything else before render.
 */

import { z } from "zod";

/** Protocol version this surface renders. */
export const A2UI_PROTOCOL_VERSION = "1.0" as const;

/** Catalog id the trusted catalog is registered under. */
export const TRUSTED_A2UI_CATALOG_ID =
  "https://multica.ai/catalogs/a2ui/v1.json";

/**
 * Component names the trusted catalog implements. Anything else is rejected
 * before render and shown as source with a diagnostic. Interactive controls
 * mirror DSH `client-ui-a2ui` (Button, TextField, Select, Checkbox, Form).
 */
export const TRUSTED_A2UI_COMPONENTS = [
  "Column",
  "Row",
  "Card",
  "Text",
  "Badge",
  "Metric",
  "DataTable",
  "DiffSummary",
  "Tabs",
  "Divider",
  "AcEvidenceReport",
  "Button",
  "TextField",
  "Select",
  "Checkbox",
  "Form",
] as const;

export type TrustedA2uiComponentName =
  (typeof TRUSTED_A2UI_COMPONENTS)[number];

const trustedComponentSet: ReadonlySet<string> = new Set(
  TRUSTED_A2UI_COMPONENTS,
);

export function isTrustedA2uiComponent(name: string): boolean {
  return trustedComponentSet.has(name);
}

/** A2UI server-to-client message types accepted on the wire. */
const MESSAGE_TYPE_KEYS = [
  "createSurface",
  "updateComponents",
  "updateDataModel",
  "deleteSurface",
] as const;

type MessageTypeKey = (typeof MESSAGE_TYPE_KEYS)[number];

const messageTypeSet: ReadonlySet<string> = new Set(MESSAGE_TYPE_KEYS);

export interface A2uiEnvelopeDiagnosis {
  /** Human-readable reason, rendered inline above the source fallback. */
  message: string;
  /** Machine-readable code for tests and telemetry. */
  code:
    | "not-json"
    | "not-object"
    | "missing-messages"
    | "empty-messages"
    | "unknown-message-type"
    | "untrusted-component"
    | "untrusted-catalog"
    | "untrusted-action"
    | "unsupported-version";
}

/**
 * Normalizes a parsed fence body to the message list the MessageProcessor
 * consumes. Accepts the shapes agents most plausibly author:
 * - `{ version, messages: [...] }`
 * - `{ version, message: {...} }` (single)
 * - a bare `[...]` array of messages
 * - a single bare `{...}` message
 */
export function normalizeA2uiMessages(
  parsed: unknown,
): { messages: Record<string, unknown>[] } | { error: string } {
  if (Array.isArray(parsed)) return { messages: parsed };
  if (typeof parsed !== "object" || parsed === null) {
    return { error: "expected a JSON object or array of A2UI messages" };
  }
  const record = parsed as Record<string, unknown>;
  if (Array.isArray(record.messages)) {
    return { messages: record.messages as Record<string, unknown>[] };
  }
  if (
    typeof record.message === "object" &&
    record.message !== null &&
    !Array.isArray(record.message)
  ) {
    return { messages: [record.message as Record<string, unknown>] };
  }
  // Bare single message: it carries exactly one known message-type key.
  const keys = Object.keys(record);
  if (keys.length > 0 && keys.every((key) => messageTypeSet.has(key))) {
    return { messages: [record] };
  }
  return {
    error:
      "expected { messages: [...] }, { message: {...} }, a message array, or a single message object",
  };
}

function collectComponentNames(
  messages: Record<string, unknown>[],
): { names: string[]; catalogIds: string[] } | { error: string } {
  const names: string[] = [];
  const catalogIds: string[] = [];
  for (const message of messages) {
    if (typeof message !== "object" || message === null) {
      return { error: "each message must be a JSON object" };
    }
    const keys = Object.keys(message).filter((key) =>
      messageTypeSet.has(key),
    );
    if (keys.length === 0) {
      return {
        error: `unknown message type (expected one of ${MESSAGE_TYPE_KEYS.join(", ")})`,
      };
    }
    for (const key of keys as MessageTypeKey[]) {
      const body = (message as Record<string, unknown>)[key];
      if (key === "createSurface") {
        // A catalog id is a trust boundary: only the trusted catalog may be
        // named. The surface host injects the trusted id when it is absent.
        const catalogId = (body as { catalogId?: unknown } | null)?.catalogId;
        if (typeof catalogId === "string") catalogIds.push(catalogId);
        continue;
      }
      if (key !== "updateComponents") continue;
      const components = (body as { components?: unknown } | null)
        ?.components;
      if (!Array.isArray(components)) continue;
      for (const component of components) {
        const name = (component as { component?: unknown } | null)
          ?.component;
        if (typeof name === "string") names.push(name);
      }
    }
  }
  return { names, catalogIds };
}

export interface ValidatedA2uiPayload {
  version: typeof A2UI_PROTOCOL_VERSION;
  catalogId: string;
  messages: Record<string, unknown>[];
}

/** One structured user action sent from an A2UI surface to the host. */
export interface A2uiUserAction {
  readonly name: string;
  readonly surfaceId: string;
  readonly sourceComponentId: string;
  readonly timestamp: string;
  readonly context: Record<string, unknown>;
  readonly userMessage?: string;
}

/** Safe wire event names: no whitespace, HTML, or control characters. */
export const A2UI_ACTION_NAME_RE = /^[a-zA-Z0-9._:-]+$/;

const ACTION_MARKER = "a2ui:userAction";

/**
 * Render one userAction as the host prompt text: a short machine-readable
 * marker followed by the canonical JSON payload (same contract as DSH
 * `client-ui-a2ui` `formatA2uiUserAction`).
 */
export function formatA2uiUserAction(action: A2uiUserAction): string {
  return `${ACTION_MARKER} ${JSON.stringify(action)}`;
}

/**
 * Shape-validate the `action` prop of one interactive component. `functionCall`
 * actions are rejected outright (this fork installs no AgentFunction caller);
 * `event` actions must carry a safe `name` and plain-object context.
 */
function validateComponentAction(
  componentName: string,
  component: Record<string, unknown>,
): A2uiEnvelopeDiagnosis | null {
  if (!("action" in component)) return null;
  const action = component.action;
  if (typeof action !== "object" || action === null || Array.isArray(action)) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} action must be an object`,
    };
  }
  const record = action as Record<string, unknown>;
  if ("functionCall" in record) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} uses a functionCall action; only event actions are allowed`,
    };
  }
  const event = record.event;
  if (typeof event !== "object" || event === null || Array.isArray(event)) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} action must carry an event`,
    };
  }
  const ev = event as Record<string, unknown>;
  if (typeof ev.name !== "string" || !A2UI_ACTION_NAME_RE.test(ev.name)) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} event.name must match ${A2UI_ACTION_NAME_RE}`,
    };
  }
  if (
    ev.context !== undefined &&
    (typeof ev.context !== "object" || ev.context === null || Array.isArray(ev.context))
  ) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} event.context must be an object`,
    };
  }
  if (
    ev.userMessage !== undefined &&
    typeof ev.userMessage !== "string" &&
    (typeof ev.userMessage !== "object" || ev.userMessage === null || Array.isArray(ev.userMessage))
  ) {
    return {
      code: "untrusted-action",
      message: `component ${JSON.stringify(componentName)} event.userMessage must be a string or binding`,
    };
  }
  return null;
}

function collectActionDiagnosis(
  messages: Record<string, unknown>[],
): A2uiEnvelopeDiagnosis | null {
  for (const message of messages) {
    const update = (message as Record<string, unknown>).updateComponents;
    const components = (update as { components?: unknown } | null | undefined)
      ?.components;
    if (!Array.isArray(components)) continue;
    for (const component of components) {
      if (typeof component !== "object" || component === null) continue;
      const record = component as Record<string, unknown>;
      const diagnosis = validateComponentAction(
        String(record.component ?? ""),
        record,
      );
      if (diagnosis !== null) return diagnosis;
    }
  }
  return null;
}

export function validateA2uiPayload(
  body: string,
): { ok: true; payload: ValidatedA2uiPayload } | { ok: false; diagnosis: A2uiEnvelopeDiagnosis } {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    return {
      ok: false,
      diagnosis: {
        code: "not-json",
        message: "a2ui block is not valid JSON",
      },
    };
  }

  if (typeof parsed !== "object" || parsed === null) {
    return {
      ok: false,
      diagnosis: {
        code: "not-object",
        message: "a2ui block must be a JSON object or array of messages",
      },
    };
  }

  const record = (
    Array.isArray(parsed) ? {} : (parsed as Record<string, unknown>)
  ) as Record<string, unknown>;
  if (
    record.version !== undefined &&
    record.version !== A2UI_PROTOCOL_VERSION
  ) {
    return {
      ok: false,
      diagnosis: {
        code: "unsupported-version",
        message: `unsupported a2ui version ${JSON.stringify(record.version)} (expected "1.0")`,
      },
    };
  }

  // Top-level catalog id is the same trust boundary as createSurface.catalogId:
  // only the trusted catalog may be named. The surface host injects the
  // trusted id when it is absent, so presence of any other value rejects.
  if (
    typeof record.catalogId === "string" &&
    record.catalogId !== TRUSTED_A2UI_CATALOG_ID
  ) {
    return {
      ok: false,
      diagnosis: {
        code: "untrusted-catalog",
        message: `untrusted catalog: ${record.catalogId} (trusted: ${TRUSTED_A2UI_CATALOG_ID})`,
      },
    };
  }

  const normalized = normalizeA2uiMessages(parsed);
  if ("error" in normalized) {
    return {
      ok: false,
      diagnosis: { code: "missing-messages", message: normalized.error },
    };
  }
  if (normalized.messages.length === 0) {
    return {
      ok: false,
      diagnosis: {
        code: "empty-messages",
        message: "a2ui block contains no messages",
      },
    };
  }

  const collected = collectComponentNames(normalized.messages);
  if ("error" in collected) {
    return {
      ok: false,
      diagnosis: {
        code: "unknown-message-type",
        message: collected.error,
      },
    };
  }

  const untrustedCatalogs = collected.catalogIds.filter(
    (catalogId) => catalogId !== TRUSTED_A2UI_CATALOG_ID,
  );
  if (untrustedCatalogs.length > 0) {
    const uniqueCatalogs = [...new Set(untrustedCatalogs)].sort();
    return {
      ok: false,
      diagnosis: {
        code: "untrusted-catalog",
        message: `untrusted catalog: ${uniqueCatalogs.join(", ")} (trusted: ${TRUSTED_A2UI_CATALOG_ID})`,
      },
    };
  }

  const untrusted = collected.names.filter(
    (name) => !isTrustedA2uiComponent(name),
  );
  if (untrusted.length > 0) {
    const unique = [...new Set(untrusted)].sort();
    return {
      ok: false,
      diagnosis: {
        code: "untrusted-component",
        message: `untrusted component${unique.length === 1 ? "" : "s"}: ${unique.join(", ")} (trusted: ${TRUSTED_A2UI_COMPONENTS.join(", ")})`,
      },
    };
  }

  const actionDiagnosis = collectActionDiagnosis(normalized.messages);
  if (actionDiagnosis !== null) {
    return { ok: false, diagnosis: actionDiagnosis };
  }

  return {
    ok: true,
    payload: {
      version: A2UI_PROTOCOL_VERSION,
      catalogId:
        typeof record.catalogId === "string"
          ? record.catalogId
          : TRUSTED_A2UI_CATALOG_ID,
      messages: normalized.messages,
    },
  };
}

/**
 * Zod guard for the custom-component schemas in catalog.ts. Kept here so
 * tests can assert the envelope and the component contracts together.
 */
export const a2uiComponentNameSchema = z.enum(TRUSTED_A2UI_COMPONENTS);
