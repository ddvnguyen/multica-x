// Browser helper for temporary per-run web access grants.
//
// After `multica access grant <host>` writes the two CF-Access headers to
// .multica/access/<host>.headers (0600) plus a <host>.json record,
// use this helper to open pages on the granted host:
//
//   node scripts/access-browser.mjs https://<granted-host>/path [--screenshot out.png] [--html out.html]
//
// The grant headers are attached ONLY to requests whose hostname is exactly
// the granted host. Every request (including each redirect hop and every
// subresource) is re-checked by Playwright route interception, so a redirect
// or link to any other host never receives the credentials, and any
// CF-Access headers already present on a non-granted request are stripped.
//
// Known limitation: WebSocket handshakes are not intercepted by page.route,
// so realtime connections opened by the page carry no grant headers.

import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

export const ACCESS_HEADER_NAMES = [
  "cf-access-client-id",
  "cf-access-client-secret",
];

const MAX_TEXT_CHARS = 20000;

// Mirror server/cmd/multica sanitizeAccessFilename: lowercase, keep
// [a-z0-9-.], map anything else to "_", trim [._] from both ends.
export function sanitizeAccessFilename(host) {
  const lowered = String(host).toLowerCase();
  let out = "";
  for (const ch of lowered) {
    if (
      (ch >= "a" && ch <= "z") ||
      (ch >= "0" && ch <= "9") ||
      ch === "-" ||
      ch === "."
    ) {
      out += ch;
    } else {
      out += "_";
    }
  }
  out = out.replace(/^[._]+/, "").replace(/[._]+$/, "");
  return out === "" ? "host" : out;
}

export function normalizeHostName(host) {
  return String(host).toLowerCase().replace(/\.+$/, "");
}

export function accessGrantFilePaths(accessDir, host) {
  const safe = sanitizeAccessFilename(host);
  return {
    headersPath: join(accessDir, safe + ".headers"),
    metaPath: join(accessDir, safe + ".json"),
  };
}

// Parse a grant .headers file: "Name: value" lines. Only the two
// CF-Access headers are accepted; both must be present and non-empty.
export function parseGrantHeaders(content) {
  const found = {};
  for (const line of String(content).split(/\r?\n/)) {
    const trimmed = line.trim();
    if (trimmed === "") continue;
    const sep = trimmed.indexOf(":");
    if (sep <= 0) continue;
    const name = trimmed.slice(0, sep).trim();
    const value = trimmed.slice(sep + 1).trim();
    const canonical = ACCESS_HEADER_NAMES.find((n) => n === name.toLowerCase());
    if (canonical === undefined) continue;
    if (value === "") {
      throw new Error("grant headers file has empty " + name + " value");
    }
    found[canonical] = value;
  }
  for (const required of ACCESS_HEADER_NAMES) {
    if (!found[required]) {
      throw new Error("grant headers file is missing " + required);
    }
  }
  return {
    "CF-Access-Client-Id": found["cf-access-client-id"],
    "CF-Access-Client-Secret": found["cf-access-client-secret"],
  };
}

// Load and validate the local grant record for a host. Fails closed: any
// missing, mismatched, unparseable, or expired grant is an error.
export async function loadGrant(accessDir, host, now = new Date()) {
  const wanted = normalizeHostName(host);
  const paths = accessGrantFilePaths(accessDir, wanted);
  let metaRaw;
  try {
    metaRaw = await readFile(paths.metaPath, "utf8");
  } catch {
    throw new Error(
      "no local access grant found for host " +
        wanted +
        " (expected " +
        paths.metaPath +
        "): grant it first with 'multica access grant <host>'",
    );
  }
  let meta;
  try {
    meta = JSON.parse(metaRaw);
  } catch (err) {
    throw new Error("could not parse " + paths.metaPath + ": " + err.message);
  }
  if (normalizeHostName(meta.host ?? "") !== wanted) {
    throw new Error(
      "local access grant record host " +
        JSON.stringify(meta.host) +
        " does not match requested host " +
        wanted,
    );
  }
  const expiresAt = new Date(meta.expires_at ?? "");
  if (Number.isNaN(expiresAt.getTime())) {
    throw new Error("local access grant for " + wanted + " has no valid expiry");
  }
  if (expiresAt.getTime() <= now.getTime()) {
    throw new Error(
      "local access grant for " +
        wanted +
        " expired at " +
        meta.expires_at +
        "; grant it again with 'multica access grant <host>'",
    );
  }
  let headersContent;
  try {
    headersContent = await readFile(paths.headersPath, "utf8");
  } catch {
    throw new Error("local access grant headers file missing: " + paths.headersPath);
  }
  return { host: wanted, expiresAt, headers: parseGrantHeaders(headersContent) };
}

// Decide the headers for one outgoing request. Grant headers are added
// only when the request hostname is exactly the granted host; on every
// other host (including redirect targets) any CF-Access headers present
// on the request are stripped instead.
function isGrantedUrlSecure(requestUrl) {
  let parsed;
  try {
    parsed = new URL(requestUrl);
  } catch {
    return false;
  }
  if (parsed.protocol === "https:") return true;
  if (parsed.protocol === "http:") {
    const host = normalizeHostName(parsed.hostname);
    return (
      host === "localhost" ||
      host === "127.0.0.1" ||
      host === "[::1]" ||
      host === "::1"
    );
  }
  return false;
}

export function routeHeaders(requestUrl, requestHeaders, grant) {
  const headers = {};
  for (const entry of Object.entries(requestHeaders ?? {})) {
    const name = entry[0];
    const value = entry[1];
    if (ACCESS_HEADER_NAMES.includes(name.toLowerCase())) continue;
    headers[name] = value;
  }
  let hostname;
  try {
    hostname = normalizeHostName(new URL(requestUrl).hostname);
  } catch {
    return headers;
  }
  if (
    hostname !== "" &&
    hostname === normalizeHostName(grant.host) &&
    isGrantedUrlSecure(requestUrl)
  ) {
    Object.assign(headers, grant.headers);
  }
  return headers;
}

const REDIRECT_STATUSES = [301, 302, 303, 307, 308];
const MAX_REDIRECTS = 20;

// Attach grant headers per request, following redirects manually hop by
// hop. route.continue({ headers }) is not enough: headers added that way
// persist across server-side redirects and the redirect hop is not
// re-intercepted, so the credentials would leak to the redirect target.
// Each hop is fetched with maxRedirects: 0 and its headers re-decided
// by routeHeaders for the hop URL before the next hop or fulfill.
export function installAccessRoute(context, grant) {
  return context.route("**/*", async (route) => {
    try {
      await followRedirects(route, grant);
    } catch {
      await route.abort("failed").catch(() => {});
    }
  });
}

async function followRedirects(route, grant) {
  const request = route.request();
  let url = request.url();
  let method = request.method();
  const initialHeaders = { ...request.headers() };
  for (const key of Object.keys(initialHeaders)) {
    if (key.toLowerCase() === "host") delete initialHeaders[key];
  }
  let headers = routeHeaders(url, initialHeaders, grant);
  let body =
    method === "GET" || method === "HEAD"
      ? undefined
      : (request.postDataBuffer() ?? undefined);
  for (let hop = 0; hop <= MAX_REDIRECTS; hop++) {
    const response = await route.fetch({
      url,
      method,
      headers,
      body,
      maxRedirects: 0,
    });
    const location = response.headers()["location"];
    const isRedirect = REDIRECT_STATUSES.includes(response.status());
    if (!isRedirect || !location || hop === MAX_REDIRECTS) {
      return route.fulfill({ response });
    }
    const nextUrl = new URL(location, url).toString();
    // Dispose intermediate redirect responses to free resources.
    await response.dispose().catch(() => {});
    const originChanged = new URL(url).origin !== new URL(nextUrl).origin;
    if (
      response.status() === 303 ||
      ((response.status() === 301 || response.status() === 302) && method === "POST")
    ) {
      method = method === "HEAD" ? "HEAD" : "GET";
      body = undefined;
      headers = Object.fromEntries(
        Object.entries(headers).filter(
          ([name]) =>
            !["content-length", "content-type"].includes(name.toLowerCase()),
        ),
      );
    }
    // Strip hop-specific and sensitive headers on redirects.
    for (const key of Object.keys(headers)) {
      const lower = key.toLowerCase();
      if (lower === "host") delete headers[key];
      if (
        originChanged &&
        (lower === "authorization" || lower === "cookie")
      ) {
        delete headers[key];
      }
    }
    headers = routeHeaders(nextUrl, headers, grant);
    url = nextUrl;
  }
}

export async function loadChromium() {
  const playwrightTest = await import("@playwright/test");
  return playwrightTest.chromium;
}

function parseArgs(argv) {
  const args = {
    url: null,
    accessDir: join(".", ".multica", "access"),
    screenshot: null,
    html: null,
    timeoutMs: 30000,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--access-dir") args.accessDir = argv[++i];
    else if (arg === "--screenshot") args.screenshot = argv[++i];
    else if (arg === "--html") args.html = argv[++i];
    else if (arg === "--timeout") args.timeoutMs = Number(argv[++i]);
    else if (arg.startsWith("--")) throw new Error("unknown flag " + arg);
    else if (args.url === null) args.url = arg;
    else throw new Error("unexpected argument " + arg);
  }
  if (!args.url) {
    throw new Error(
      "usage: node scripts/access-browser.mjs <url> [--access-dir <dir>] [--screenshot <path>] [--html <path>] [--timeout <ms>]",
    );
  }
  if (!Number.isFinite(args.timeoutMs) || args.timeoutMs <= 0) {
    throw new Error("--timeout must be a positive number of milliseconds");
  }
  return args;
}

export async function main(argv = process.argv.slice(2)) {
  const args = parseArgs(argv);
  const url = new URL(args.url);
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error("only http(s) URLs are supported: " + args.url);
  }
  if (url.username !== "" || url.password !== "") {
    throw new Error("URLs with embedded credentials are not supported");
  }
  const grant = await loadGrant(args.accessDir, url.hostname);

  const chromium = await loadChromium();
  const browser = await chromium.launch({ headless: true });
  try {
    const context = await browser.newContext({
      viewport: { width: 1600, height: 1300 },
    });
    await installAccessRoute(context, grant);
    const page = await context.newPage();
    await page.goto(url.toString(), { waitUntil: "load", timeout: args.timeoutMs });
    // Best effort: give the page a moment to settle, but never fail the
    // fetch because the network never goes idle (long-polling pages).
    await page.waitForLoadState("networkidle", { timeout: 3000 }).catch(() => {});
    if (args.screenshot) {
      await page.screenshot({ path: args.screenshot, fullPage: true });
    }
    if (args.html) {
      await writeFile(args.html, await page.content(), "utf8");
    }
    const text = await page.evaluate(() => document.body?.innerText ?? "");
    process.stdout.write(text.slice(0, MAX_TEXT_CHARS));
    if (text.length > MAX_TEXT_CHARS) process.stdout.write("\n[truncated]");
    process.stdout.write("\n");
  } finally {
    await browser.close();
  }
}

const invokedDirectly =
  process.argv[1] !== undefined &&
  import.meta.url === pathToFileURL(process.argv[1]).href;
if (invokedDirectly) {
  main().catch((err) => {
    process.stderr.write("access-browser: " + err.message + "\n");
    process.exitCode = 1;
  });
}
