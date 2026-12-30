import type { IncomingMessage, ServerResponse } from "node:http";
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Duplex } from "node:stream";
import type { DshHostContext } from "./dsh.js";
import { createExternalWriterDelegate } from "./external-writer.js";
import {
  MulticaProxy,
  PROXY_PREFIX,
  PROXY_WS_PATH,
  resolveSettings,
  sendJson,
} from "./proxy.js";

/**
 * Host face of the Multica panel.
 *
 * It owns one thing: the `/multica` transport the browser island calls. The
 * island itself is the package's `./client` export, which dsh discovers through
 * the `dsh.client` declaration in `package.json`; this half exists so the
 * Multica credential never leaves the dsh process.
 *
 * A row that is missing its server URL or token still activates: the routes
 * answer 503 with the reason, and `/multica/config` carries that reason to the
 * island, instead of the plugin failing and taking the rail row down with it.
 */
// Cordis 4's object form of `inject` requires every declared key (the fiber
// stays INACTIVE until each service exists); there is no `required: false`.
// `externalWriters` is optional and only offered by M-913 hosts, so it is not
// declared here; `apply` opens an optional `ctx.inject(["externalWriters"])`
// child scope instead, whose callback runs whenever the service appears
// (including after `apply`) and never when it is absent.
export const inject = ["webServer", "connection", "connection.authentication"] as const;

/** Same path the island reads; kept here so the two faces cannot drift. */
export const CONFIG_PATH = `${PROXY_PREFIX}/config`;

/** Same-origin path prefix the island's bundled font files are served under. */
export const ASSETS_PATH = `${PROXY_PREFIX}/assets/`;

/** Only the woff2 files copied by `scripts/copy-fonts.mjs` are addressable. */
const ASSET_NAME = /^[A-Za-z0-9][A-Za-z0-9._-]*\.woff2$/;

/** The compiled `lib/assets` directory beside this host module. */
function assetDirectory(): string {
  return join(dirname(fileURLToPath(import.meta.url)), "assets");
}

/**
 * Serve one bundled asset under `/multica/assets/`, or answer false when the
 * request is not an asset request at all.
 *
 * The island's typography is shipped as woff2 files (the client bundle keeps
 * only the @font-face rules), and the host face is the only part that can
 * read them from the installed package. The filename is allowlisted to a
 * plain woff2 basename, so no request can walk out of the assets directory.
 */
export async function serveIslandAsset(
  req: IncomingMessage,
  res: ServerResponse,
  directory: string = assetDirectory(),
): Promise<boolean> {
  const pathname = new URL(req.url ?? "/", "http://dsh.invalid").pathname;
  if (!pathname.startsWith(ASSETS_PATH)) return false;
  if (req.method !== "GET" && req.method !== "HEAD") {
    res.writeHead(405, { "content-type": "text/plain; charset=utf-8" });
    res.end("method not allowed");
    return true;
  }
  const name = pathname.slice(ASSETS_PATH.length);
  if (!ASSET_NAME.test(name)) {
    res.writeHead(404, { "content-type": "application/json" });
    res.end(JSON.stringify({ error: "not found" }));
    return true;
  }
  try {
    const body = await readFile(join(directory, name));
    res.writeHead(200, {
      "content-type": "font/woff2",
      "content-length": String(body.byteLength),
      "cache-control": "public, max-age=86400",
      "x-content-type-options": "nosniff",
    });
    res.end(req.method === "HEAD" ? undefined : body);
  } catch {
    res.writeHead(404, { "content-type": "application/json" });
    res.end(JSON.stringify({ error: "not found" }));
  }
  return true;
}

export function apply(ctx: DshHostContext, config?: unknown): void {
  const { settings, problem, daemonId } = resolveSettings(config);
  const proxy = settings === null ? null : new MulticaProxy(settings);

  // The session gate moved between harness generations (M-377): the certified
  // line exposes `requestRejection()`, the merged line exposes `admit()`.
  // Probe the new shape first and fall back to the old one, so this row runs
  // on both. Calling a missing method would throw (optional chaining only
  // skips a missing connection, not a missing method), which the webserver
  // answers as an empty 400 — the M-377 `/multica/config` regression.
  const refusal = (req: IncomingMessage): number | undefined => {
    const connection = ctx.connection;
    if (connection === undefined) return undefined;
    if (typeof connection.admit === "function") {
      const admission = connection.admit({ headers: req.headers });
      return "rejection" in admission && admission.rejection !== undefined
        ? admission.rejection
        : undefined;
    }
    if (typeof connection.requestRejection === "function") {
      return connection.requestRejection({ headers: req.headers });
    }
    return undefined;
  };

  ctx.effect(() => {
    const offConfig = ctx.webServer.register({
      kind: "exact",
      path: CONFIG_PATH,
      handler: (req: IncomingMessage, res: ServerResponse) => {
        const rejected = refusal(req);
        if (rejected !== undefined) {
          sendJson(res, rejected, { error: "not this dsh session" });
          return;
        }
        if (req.method !== "GET" && req.method !== "HEAD") {
          sendJson(res, 405, { error: "method not allowed" });
          return;
        }
        // Nothing secret here: the island needs the workspace and the realtime
        // path, and the token it must never see.
        sendJson(res, 200, {
          wsPath: PROXY_WS_PATH,
          workspaceSlug: settings?.workspaceSlug ?? "",
          // The "All projects" default folder (M-159); a project addresses its
          // own local_directory resource instead. Not a credential.
          workspaceFolder: settings?.workspaceFolder ?? "",
          // This host's daemon id (S4): lets the island tell whether a task's
          // worktree lives on this host. Not a credential.
          daemonId,
          problem,
        });
      },
    });

    const offHttp = ctx.webServer.register({
      kind: "prefix",
      path: PROXY_PREFIX,
      handler: async (req, res) => {
        const rejected = refusal(req);
        if (rejected !== undefined) {
          sendJson(res, rejected, { error: "not this dsh session" });
          return;
        }
        if (await serveIslandAsset(req, res)) return;
        if (proxy === null) {
          sendJson(res, 503, { error: problem ?? "multica is not configured" });
          return;
        }
        await proxy.handleHttp(req, res);
      },
    });

    const offUpgrade = ctx.webServer.registerUpgrade({
      path: PROXY_WS_PATH,
      handler: (req: IncomingMessage, socket: Duplex, head: Buffer) => {
        const rejected = refusal(req);
        if (rejected !== undefined) {
          socket.write(`HTTP/1.1 ${rejected} Rejected\r\nconnection: close\r\n\r\n`);
          socket.destroy();
          return;
        }
        if (proxy === null) {
          socket.write(
            `HTTP/1.1 503 Service Unavailable\r\ncontent-type: application/json\r\nconnection: close\r\n\r\n${JSON.stringify({ error: problem ?? "multica is not configured" })}`,
          );
          socket.destroy();
          return;
        }
        proxy.handleUpgrade(req, socket, head);
      },
    });

    return () => {
      offConfig();
      offHttp();
      offUpgrade();
    };
  }, "multica: /multica transport");

  if (settings !== null && typeof ctx.inject === "function") {
    const delegate = createExternalWriterDelegate(settings);
    ctx.inject(["externalWriters"], (scope) => {
      scope.effect(() => scope.externalWriters.register(delegate), "multica: externalWriters");
    });
  }
}
