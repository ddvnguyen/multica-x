/**
 * A2UI surface host (M-883, Slice 2).
 *
 * NEVER imported statically — `a2ui-block.tsx` loads this module through an
 * effect-driven `import()` so `@a2ui/*` stays out of the static graph (SSR
 * `renderToString` never suspends, non-a2ui chats pay zero bundle cost).
 *
 * The host owns one MessageProcessor per settled payload, normalizes the
 * envelope (injects the trusted catalog id, synthesizes a missing
 * createSurface), feeds the messages, and renders every resulting surface.
 * Display-only: no outbound listener, no AgentFunctions.
 *
 * Lifecycle: the processor is created inside an effect (not `useMemo`) so
 * StrictMode's mount → cleanup → remount sequence — dev and the e2e harness —
 * ends with a live processor instead of a disposed one. Unmount still
 * disposes; a body change disposes the old processor and builds a new one.
 */

import { useEffect, useState } from "react";
import { A2uiSurface } from "@a2ui/react";
import {
  MessageProcessor,
  STRICT_VALIDATION,
  type ProcessableMessagePayload,
} from "@a2ui/web_core";
import { trustedA2uiCatalog } from "./catalog";
import { TRUSTED_A2UI_CATALOG_ID } from "./schema";

function withTrustedCatalogId(
  messages: Record<string, unknown>[],
): Record<string, unknown>[] {
  const created = new Set<string>();
  const out: Record<string, unknown>[] = [];
  for (const message of messages) {
    const record = message as Record<string, Record<string, unknown>>;
    const create = record.createSurface;
    if (
      create &&
      typeof create === "object" &&
      typeof create.surfaceId === "string"
    ) {
      created.add(create.surfaceId);
      out.push(
        create.catalogId
          ? message
          : {
              ...message,
              createSurface: {
                ...create,
                catalogId: TRUSTED_A2UI_CATALOG_ID,
              },
            },
      );
      continue;
    }
    const update = record.updateComponents;
    if (
      update &&
      typeof update === "object" &&
      typeof update.surfaceId === "string" &&
      !created.has(update.surfaceId)
    ) {
      created.add(update.surfaceId);
      out.push({
        version: "1.0",
        createSurface: {
          surfaceId: update.surfaceId,
          catalogId: TRUSTED_A2UI_CATALOG_ID,
        },
      });
    }
    out.push(message);
  }
  return out;
}

type TrustedProcessor = ReturnType<typeof buildProcessor>;

/** One-line reason for a rejected payload, safe to show in the diagnostic. */
function describeError(error: unknown): string {
  if (error instanceof Error && error.message.length > 0) return error.message;
  return String(error);
}

function buildProcessor(messages: Record<string, unknown>[]) {
  // Strict validation is the second enforcement layer behind the envelope
  // allowlist in schema.ts: unknown components, orphan subtrees, dangling
  // child refs, and a missing root are processing errors, not silent gaps.
  const next = new MessageProcessor([trustedA2uiCatalog], undefined, {
    version: "1.0",
    validationConfig: STRICT_VALIDATION,
  });
  next.processMessages(
    withTrustedCatalogId(messages) as unknown as ProcessableMessagePayload,
  );
  return next;
}

export function A2uiSurfaceHost({
  body,
  messages,
  onError,
}: {
  /** Raw fence body: memo key (the payload is settled — closed fence only). */
  body: string;
  messages: Record<string, unknown>[];
  /**
   * Reports a payload the processor rejected. Without it the host has no
   * surface to render and returns null, which would leave the block blank
   * after RichPre already unwrapped the `<pre>` source view.
   */
  onError?: (message: string) => void;
}) {
  const [processor, setProcessor] = useState<TrustedProcessor | null>(null);

  useEffect(() => {
    let next: TrustedProcessor | null = null;
    try {
      next = buildProcessor(messages);
      if (next.getSurfaces().size === 0) {
        next.dispose();
        next = null;
        onError?.("a2ui payload produced no renderable surface");
      }
    } catch (error) {
      next = null;
      onError?.(
        `a2ui payload rejected by strict validation: ${describeError(error)}`,
      );
    }
    setProcessor(next);
    return () => {
      next?.dispose();
    };
    // Settled payload: rebuild only when the body changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [body]);

  if (processor == null) return null;
  const surfaces = Array.from(processor.getSurfaces().values());
  if (surfaces.length === 0) return null;
  return (
    <>
      {surfaces.map((surface) => (
        <A2uiSurface key={surface.id} surface={surface} />
      ))}
    </>
  );
}
