export type MmxApiRequestInit = RequestInit & {
  readOnly?: boolean;
  failUnanswered?: boolean;
};

/**
 * Runtime subset of `ApiClient` consumed by fork-only MMX method modules.
 *
 * Methods are attached directly to `ApiClient.prototype` via
 * `attachMethods`, so `this` is always the live `ApiClient` instance and
 * `fetch` / `fetchRaw` remain `private` on the public `ApiClient` surface.
 */
export interface MmxApiTransport {
  fetch<T>(path: string, init?: MmxApiRequestInit): Promise<T>;
  fetchRaw(
    path: string,
    init?: MmxApiRequestInit & { extraHeaders?: Record<string, string> },
  ): Promise<Response>;
}

/**
 * Explicit workspace-ID header scope that suppresses the ambient route slug.
 * Matches `workspaceHeader({ workspaceId })` in `packages/core/api/client.ts`.
 */
export function workspaceIdHeader(workspaceId: string): Record<string, string> {
  return { "X-Workspace-Slug": "", "X-Workspace-ID": workspaceId };
}

/**
 * Copies methods onto a class prototype as non-enumerable, writable,
 * configurable properties — matching native ES6 class method descriptors.
 */
export function attachMethods<T extends object>(
  proto: T,
  ...sources: readonly object[]
): void {
  for (const source of sources) {
    for (const key of Object.keys(source)) {
      const descriptor = Object.getOwnPropertyDescriptor(source, key);
      if (!descriptor) continue;
      Object.defineProperty(proto, key, {
        ...descriptor,
        enumerable: false,
      });
    }
  }
}
