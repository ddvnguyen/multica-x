#!/usr/bin/env node
/**
 * Tiered Playwright engine helper (M-883, Slice 2 / AC4).
 *
 * Agent scripts and smoke specs pick a browser tier without hardcoding one:
 *
 *   PLAYWRIGHT_ENGINE=obscura  connect to a running `obscura serve` over CDP
 *                              (lightweight DOM/API/smoke runs, ~30-110 MB)
 *   PLAYWRIGHT_ENGINE=chromium  launch full Chromium (Blink parity, visual
 *                              gates, screenshots >= 1300px)
 *
 * When unset, the engine defaults to `chromium`: that preserves every
 * existing spec's behavior until M-882 lands `/mnt/workspace/bin/obscura`,
 * at which point the default flips to `obscura` and Chromium stays mandatory
 * for `e2e/island-parity.spec.ts` and `in_review` light/dark gates.
 *
 * Runs under plain node AND Bun (`/home/ddv/.bun/bin/bun`) and on hosted CI.
 * On the host, Chromium's profile/socket parent is forced under
 * `/mnt/workspace/tmp/` so long workdir checkouts never hit `Socket path too
 * long`; a runner without that path falls back to `RUNNER_TEMP` or the OS
 * tmpdir instead of failing on an unwritable mount.
 */
import { accessSync, constants, existsSync, mkdirSync } from "node:fs";
import { tmpdir as osTmpdir } from "node:os";
import { join } from "node:path";

import { chromium } from "@playwright/test";

export const PLAYWRIGHT_ENGINES = ["obscura", "chromium"];

/** Pinned install location (M-882 owns provisioning this binary). */
export function obscuraBinaryPath() {
  return "/mnt/workspace/bin/obscura";
}

/** CDP endpoint of the running `obscura serve` instance. */
export function obscuraCdpEndpoint(env = process.env) {
  return env.OBSCURA_CDP_ENDPOINT ?? "ws://127.0.0.1:9222";
}

/**
 * Explicit Chromium binary (full `chrome` or `chrome-headless-shell`).
 * Empty by default: Playwright launches its pinned browser. Set it where the
 * pinned build is not installed (e.g. a disk-full host with a pre-seeded
 * `ms-playwright` cache from a previous Playwright minor).
 */
export function chromiumExecutablePath(env = process.env) {
  return env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH ?? null;
}

/**
 * Thrown when a leg cannot run in this environment (missing obscura binary,
 * unreachable CDP endpoint). Callers (and the smoke script) treat this as a
 * skip-with-reason, never as a pass.
 */
export class EngineSkipError extends Error {
  constructor(engine, reason) {
    super(`[${engine}] skipped: ${reason}`);
    this.name = "EngineSkipError";
    this.engine = engine;
  }
}

/**
 * Reads PLAYWRIGHT_ENGINE. Unknown values throw — a typo must fail loudly,
 * never silently run the wrong tier.
 */
export function resolveEngine(env = process.env) {
  const raw = (env.PLAYWRIGHT_ENGINE ?? "chromium").trim().toLowerCase();
  if (!PLAYWRIGHT_ENGINES.includes(raw)) {
    throw new Error(
      `[playwright-engine] unknown PLAYWRIGHT_ENGINE=${JSON.stringify(env.PLAYWRIGHT_ENGINE)} (expected one of ${PLAYWRIGHT_ENGINES.join(", ")})`,
    );
  }
  return raw;
}

/** Longest base we accept: it still leaves room for `/pw-<pid>-<time36>` plus Chromium's own profile/socket segments. */
const MAX_SHORT_TMP_BASE = 40;

/**
 * Candidate parents for a redirected tmpdir, in preference order: the host's
 * workspace disk first, then the CI runner's temp dir and the OS tmpdir, so a
 * hosted runner that has no writable `/mnt/workspace` still gets a short path.
 *
 * @returns The candidate bases for this process.
 */
export function shortTmpdirBases(env = process.env) {
  return ["/mnt/workspace/tmp", env.RUNNER_TEMP, env.DSH_SHORT_TMPDIR, osTmpdir()].filter(
    (base) => typeof base === "string" && base.length > 0,
  );
}

/**
 * Whether a base can host the redirected tmpdir: short enough, no spaces, and
 * actually writable (created if missing).
 *
 * Never touches /proc, /sys, or /dev: mkdir under those trees can hang
 * indefinitely on Linux (Node v24, `pnpm test:scripts` → 30m frontend-build
 * timeout), so such bases reject immediately without a filesystem call.
 */
function isWritableShortBase(base) {
  if (base.length > MAX_SHORT_TMP_BASE || base.includes(" ")) return false;
  if (base === "/proc" || base.startsWith("/proc/") || base.startsWith("/sys/") || base.startsWith("/dev/")) return false;
  try {
    mkdirSync(base, { recursive: true });
    accessSync(base, constants.W_OK);
    return true;
  } catch {
    return false;
  }
}

/**
 * Chromium packs profile + DevTools socket paths under TMPDIR; a long
 * checkout workdir (or a deep TMPDIR) exceeds the ~108-char unix socket
 * limit and the browser dies with `Socket path too long`. When the current
 * tmpdir is roomy the process is left alone; otherwise a short directory
 * under the first writable base (host workspace disk, then the runner's temp
 * dir, then the OS tmpdir) is created and exported for this process.
 *
 * @param env - environment to read and mutate.
 * @param bases - candidate parents, in preference order.
 * @returns `{ dir, changed }` — the tmpdir now in force.
 * @throws when no candidate base is short and writable.
 */
export function ensureShortTmpdir(
  env = process.env,
  bases = shortTmpdirBases(env),
) {
  const current = env.TMPDIR ?? env.TMP ?? osTmpdir();
  // 48 chars leaves headroom for "<tmp>/playwright_chromiumdev_profile-XXXX/default/DevToolsActivePort".
  if (current.length <= 48 && !current.includes(" ")) {
    return { dir: current, changed: false };
  }
  const base = bases.find((candidate) => isWritableShortBase(candidate));
  if (base === undefined) {
    throw new Error(
      `[playwright-engine] no writable short tmpdir base (tried ${JSON.stringify(bases)})`,
    );
  }
  const dir = join(base, `pw-${process.pid}-${Date.now().toString(36)}`);
  mkdirSync(dir, { recursive: true });
  env.TMPDIR = dir;
  env.TMP = dir;
  env.TEMP = dir;
  return { dir, changed: true };
}

/**
 * Launches (or connects to) the requested tier.
 *
 * - chromium: applies the TMPDIR guard, then `chromium.launch()`.
 * - obscura: requires the pinned binary AND a reachable CDP endpoint, then
 *   `chromium.connectOverCDP(endpoint)`. Throws EngineSkipError otherwise.
 *
 * The caller owns `browser.close()`.
 */
export async function launchTieredBrowser(options = {}) {
  const { engine = resolveEngine(), headless = true, executablePath = chromiumExecutablePath() } = options;
  if (engine === "obscura") {
    if (!existsSync(obscuraBinaryPath())) {
      throw new EngineSkipError(
        "obscura",
        `${obscuraBinaryPath()} not installed yet (M-882); set PLAYWRIGHT_ENGINE=chromium`,
      );
    }
    const endpoint = obscuraCdpEndpoint();
    try {
      const browser = await chromium.connectOverCDP(endpoint);
      return { browser, engine, endpoint };
    } catch (error) {
      throw new EngineSkipError(
        "obscura",
        `no obscura serve reachable at ${endpoint} (${error instanceof Error ? error.message : String(error)})`,
      );
    }
  }
  const { dir, changed } = ensureShortTmpdir();
  if (changed) {
    console.error(`[playwright-engine] TMPDIR redirected to ${dir}`);
  }
  const launchOptions = { headless };
  // Explicit binary (PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH): used where the
  // pinned build is not installed. Never silently substituted — it is either
  // set or absent.
  const browser = await chromium.launch(
    executablePath
      ? { ...launchOptions, executablePath }
      : launchOptions,
  );
  return { browser, engine, endpoint: null };
}
