#!/usr/bin/env node
/**
 * Smoke runner for the tiered Playwright engine helper (M-883, Slice 2).
 *
 * Exercises BOTH legs the same way and prints one JSON result per line:
 *
 *   bun scripts/playwright-engine.smoke.mjs
 *   node scripts/playwright-engine.smoke.mjs
 *
 * A leg that cannot run in this environment (no obscura binary yet, no CDP
 * endpoint) reports `"status": "skipped"` with the reason — that is expected
 * until M-882 lands. Exit code is nonzero only on a hard failure, never on a
 * skip.
 */
import {
  EngineSkipError,
  launchTieredBrowser,
  obscuraBinaryPath,
  resolveEngine,
} from "./playwright-engine.mjs";

const TARGETS = ["chromium", "obscura"];

function nowMs() {
  return Number(process.hrtime.bigint() / 1_000_000n);
}

async function smokeLeg(engine) {
  const started = nowMs();
  let browser = null;
  try {
    ({ browser } = await launchTieredBrowser({ engine }));
    const page = await browser.newPage({ viewport: { width: 800, height: 1300 } });
    await page.goto("data:text/html,<title>smoke</title><h1>a2ui smoke</h1>");
    const title = await page.evaluate(() => document.title);
    const shot = await page.screenshot();
    await page.close();
    return {
      engine,
      status: title === "smoke" && shot.length > 0 ? "passed" : "failed",
      detail: `title=${JSON.stringify(title)} screenshotBytes=${shot.length}`,
      elapsedMs: nowMs() - started,
    };
  } catch (error) {
    if (error instanceof EngineSkipError) {
      return { engine, status: "skipped", detail: error.message, elapsedMs: nowMs() - started };
    }
    return {
      engine,
      status: "failed",
      detail: error instanceof Error ? error.stack ?? error.message : String(error),
      elapsedMs: nowMs() - started,
    };
  } finally {
    await browser?.close().catch(() => {});
  }
}

const results = [];
for (const engine of TARGETS) {
  // eslint-disable-next-line no-await-in-loop
  results.push(await smokeLeg(engine));
}

for (const result of results) {
  console.log(JSON.stringify(result));
}

console.error(
  `[playwright-engine] resolved default=${resolveEngine()} obscuraBinary=${obscuraBinaryPath()}`,
);

if (results.some((result) => result.status === "failed")) {
  process.exit(1);
}
