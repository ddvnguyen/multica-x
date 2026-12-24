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
 * M-884/M-885: `processor.model.onAction` is forwarded as structured
 * `A2uiUserAction` values to the optional `onAction` handler (supplied by
 * `A2uiActionProvider`); without a handler interactive controls are inert. No
 * outbound listener, no AgentFunctions.
 *
 * Lifecycle: the processor is created inside an effect (not `useMemo`) so
 * StrictMode's mount → cleanup → remount sequence — dev and the e2e harness —
 * ends with a live processor instead of a disposed one. Unmount still
 * disposes; a body change disposes the old processor and builds a new one.
 */

import { useEffect, useRef, useState } from "react";
import { A2uiSurface } from "@a2ui/react";
import {
  MessageProcessor,
  STRICT_VALIDATION,
  type ProcessableMessagePayload,
} from "@a2ui/web_core";
import { trustedA2uiCatalog } from "./catalog";
import {
  TRUSTED_A2UI_CATALOG_ID,
  type A2uiUserAction,
} from "./schema";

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

function toUserAction(payload: {
  name: string;
  surfaceId: string;
  sourceComponentId: string;
  timestamp: string;
  context: Record<string, unknown>;
  userMessage?: string;
}): A2uiUserAction {
  const action: A2uiUserAction = {
    name: payload.name,
    surfaceId: payload.surfaceId,
    sourceComponentId: payload.sourceComponentId,
    timestamp: payload.timestamp,
    context: payload.context ?? {},
  };
  return payload.userMessage !== undefined && payload.userMessage.length > 0
    ? { ...action, userMessage: payload.userMessage }
    : action;
}

export function A2uiSurfaceHost({
  body,
  messages,
  onAction,
  onError,
}: {
  /** Raw fence body: memo key (the payload is settled — closed fence only). */
  body: string;
  messages: Record<string, unknown>[];
  /** Optional host routing for interactive `event` actions. */
  onAction?: (action: A2uiUserAction) => void | Promise<void>;
  /**
   * Reports a payload the processor rejected. Without it the host has no
   * surface to render and returns null, which would leave the block blank
   * after RichPre already unwrapped the `<pre>` source view.
   */
  onError?: (message: string) => void;
}) {
  const [processor, setProcessor] = useState<TrustedProcessor | null>(null);
  const actionRef = useRef(onAction);
  actionRef.current = onAction;

  useEffect(() => {
    let next: TrustedProcessor | null = null;
    let subscription: { unsubscribe(): void } | null = null;
    try {
      next = buildProcessor(messages);
      if (next.getSurfaces().size === 0) {
        next.dispose();
        next = null;
        onError?.("a2ui payload produced no renderable surface");
      } else {
        subscription = next.model.onAction.subscribe((payload) => {
          const handler = actionRef.current;
          if (!handler) return;
          try {
            void Promise.resolve(handler(toUserAction(payload))).catch(
              () => undefined,
            );
          } catch {
            // A host handler error never breaks the settled surface.
          }
        });
      }
    } catch (error) {
      next = null;
      onError?.(
        `a2ui payload rejected by strict validation: ${describeError(error)}`,
      );
    }
    setProcessor(next);
    return () => {
      subscription?.unsubscribe();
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
