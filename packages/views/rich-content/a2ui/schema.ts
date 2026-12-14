/**
 * Wire-format envelope for fenced ```a2ui blocks (M-883, Slice 2).
 *
 * Agents author declarative A2UI JSON inside a CLOSED fence; this module
 * validates the envelope BEFORE anything reaches the MessageProcessor, so a
 * malformed or uncatalogued payload degrades to a readable source view with
 * an inline diagnostic instead of crashing the surface.
 *
 * Display-only v1: protocol version "1.0", no AgentFunctions, no userAction.
 * Interactive callbacks arrive in Slice 3 (M-884).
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
 * Component names the trusted catalog implements. Anything else — including
 * upstream interactive inputs (Button, TextField, …) — is rejected before
 * render and shown as source with a diagnostic.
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
