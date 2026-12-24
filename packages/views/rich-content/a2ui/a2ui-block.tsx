/**
 * A2UI rich leaf (M-883, Slice 2).
 *
 * Reached only from `RichFenceBlock` when `shouldUpgradeFence("a2ui", true)`
 * held, so the fence is known-closed; `a2ui-block` additionally re-validates
 * the envelope so a structurally valid fence with an untrusted payload still
 * degrades to source + an inline diagnostic instead of throwing.
 *
 * Loading: `@a2ui/*` is fetched through an effect-driven `import()` (the
 * mermaid-diagram.tsx pattern), so SSR `renderToString` and the first frame
 * render a static placeholder and never suspend; the static graph keeps zero
 * A2UI weight for surfaces that never use it.
 *
 * M-884/M-885: interactive `event` actions are forwarded to the enclosing
 * `A2uiActionProvider` handler; without a provider (or outside its scope) the
 * controls render but stay inert (read-only default).
 */

import {
  useEffect,
  useMemo,
  useState,
  type ComponentType,
  type ReactNode,
} from "react";
import { CodeBlockShell, StaticCodeBody } from "../rich-code-block";
import { useA2uiActionHandler } from "./action-context";
import { validateA2uiPayload, type A2uiUserAction } from "./schema";

type SurfaceHostProps = {
  body: string;
  messages: Record<string, unknown>[];
  onAction?: (action: A2uiUserAction) => void | Promise<void>;
  onError?: (message: string) => void;
};

export function A2uiBlock({
  body,
  title,
}: {
  body: string;
  /** From the fence info string: ```a2ui title="…". */
  title?: string | null;
}) {
  const validated = useMemo(() => validateA2uiPayload(body), [body]);
  const onUserAction = useA2uiActionHandler();
  const [host, setHost] = useState<{
    SurfaceHost: ComponentType<SurfaceHostProps>;
  } | null>(null);
  // Processor failures arrive after render, so they are keyed by body: a new
  // payload never inherits the previous one's diagnostic.
  const [failure, setFailure] = useState<{
    body: string;
    message: string;
  } | null>(null);

  useEffect(() => {
    if (!validated.ok) return;
    let cancelled = false;
    void import("./a2ui-surface").then((module) => {
      if (!cancelled) setHost({ SurfaceHost: module.A2uiSurfaceHost });
    });
    return () => {
      cancelled = true;
    };
  }, [validated, body]);

  if (!validated.ok) {
    return <A2uiFallback body={body} diagnosis={validated.diagnosis.message} />;
  }

  if (failure !== null && failure.body === body) {
    return <A2uiFallback body={body} diagnosis={failure.message} />;
  }

  if (host == null) {
    return <A2uiLoading title={title} />;
  }

  return (
    <div className="min-w-0">
      <host.SurfaceHost
        body={body}
        messages={validated.payload.messages}
        onAction={onUserAction ?? undefined}
        onError={(message) => setFailure({ body, message })}
      />
    </div>
  );
}

/** Loading placeholder: reserves space, announces nothing (nothing is wrong). */
function A2uiLoading({ title }: { title?: string | null }) {
  return (
    <div
      className="w-full rounded-md border border-border/50 bg-muted/20"
      style={{ minHeight: 120 }}
      aria-hidden="true"
      data-a2ui-loading={title ?? ""}
    />
  );
}

/**
 * Fallback chrome (M-883 review check #1): rejected payloads render as the
 * same `CodeBlockShell` + `StaticCodeBody` source view every other fence
 * gets, with the machine-checked reason inline above it.
 */
function A2uiFallback({
  body,
  diagnosis,
}: {
  body: string;
  diagnosis: string;
}): ReactNode {
  return (
    <div className="min-w-0">
      <div
        role="note"
        className="mb-2 rounded-md border border-warning/40 bg-warning/10 px-3 py-1.5 text-caption text-warning"
      >
        {diagnosis}
      </div>
      <CodeBlockShell language="a2ui" code={body}>
        <StaticCodeBody language="a2ui" body={body} />
      </CodeBlockShell>
    </div>
  );
}
