import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";

import {
  EngineSkipError,
  PLAYWRIGHT_ENGINES,
  chromiumExecutablePath,
  ensureShortTmpdir,
  launchTieredBrowser,
  obscuraBinaryPath,
  obscuraCdpEndpoint,
  resolveEngine,
} from "./playwright-engine.mjs";

test("resolveEngine defaults to chromium and validates input", () => {
  assert.equal(resolveEngine({}), "chromium");
  assert.equal(resolveEngine({ PLAYWRIGHT_ENGINE: "obscura" }), "obscura");
  assert.equal(resolveEngine({ PLAYWRIGHT_ENGINE: " Chromium " }), "chromium");
  assert.throws(() => resolveEngine({ PLAYWRIGHT_ENGINE: "firefox" }), /unknown PLAYWRIGHT_ENGINE/);
});

test("engine list stays a two-tier contract", () => {
  assert.deepEqual([...PLAYWRIGHT_ENGINES].sort(), ["chromium", "obscura"]);
});

test("obscura paths honor their env overrides", () => {
  assert.equal(obscuraBinaryPath(), "/mnt/workspace/bin/obscura");
  assert.equal(obscuraCdpEndpoint({}), "ws://127.0.0.1:9222");
  assert.equal(
    obscuraCdpEndpoint({ OBSCURA_CDP_ENDPOINT: "ws://127.0.0.1:9999" }),
    "ws://127.0.0.1:9999",
  );
  assert.ok(!obscuraBinaryPath().startsWith("/tmp/"));
});

test("ensureShortTmpdir keeps a roomy tmpdir untouched", () => {
  const env = { TMPDIR: "/mnt/workspace/tmp" };
  const { dir, changed } = ensureShortTmpdir(env);
  assert.equal(dir, "/mnt/workspace/tmp");
  assert.equal(changed, false);
  assert.equal(env.TMPDIR, "/mnt/workspace/tmp");
});

test("ensureShortTmpdir redirects a long tmpdir under /mnt/workspace/tmp", () => {
  const long = `/very/long/workdir/checkout/path/that/would/blow/the/unix/socket/limit/${"x".repeat(40)}`;
  assert.ok(long.length > 48);
  const env = { TMPDIR: long };
  const { dir, changed } = ensureShortTmpdir(env);
  assert.equal(changed, true);
  assert.ok(dir.startsWith("/mnt/workspace/tmp/pw-"));
  assert.ok(!dir.includes(" "));
  assert.equal(env.TMPDIR, dir);
  assert.equal(env.TMP, dir);
  assert.equal(env.TEMP, dir);
  assert.ok(existsSync(dir));
});

test("obscura leg runs live when provisioned, else skips with a reason", async () => {
  if (existsSync(obscuraBinaryPath())) {
    // Binary present: only assert the leg resolves to a skip-or-browser
    // outcome without throwing anything unexpected.
    try {
      const { browser } = await launchTieredBrowser({ engine: "obscura" });
      await browser.close();
    } catch (error) {
      assert.ok(error instanceof EngineSkipError);
    }
    return;
  }
  await assert.rejects(
    () => launchTieredBrowser({ engine: "obscura" }),
    (error) => {
      assert.ok(error instanceof EngineSkipError);
      assert.match(error.message, /not installed yet \(M-882\)/);
      return true;
    },
  );
});

test("chromium leg launches, evaluates, and screenshots", async (t) => {
  let browser;
  let engine;
  try {
    ({ browser, engine } = await launchTieredBrowser({ engine: "chromium" }));
  } catch (error) {
    // No pinned browser installed in this environment (and no
    // PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH override): skip with the reason
    // instead of failing — the live leg is evidenced by the smoke script run
    // where a browser is available. CI installs browsers, so it runs there.
    if (
      !chromiumExecutablePath() &&
      error instanceof Error &&
      /Executable doesn't exist/.test(error.message)
    ) {
      t.skip(`no Chromium browser installed: ${error.message.split("\n")[0]}`);
      return;
    }
    throw error;
  }
  try {
    assert.equal(engine, "chromium");
    const page = await browser.newPage();
    await page.goto("data:text/html,<title>smoke</title><h1>hi</h1>");
    assert.equal(await page.evaluate(() => document.title), "smoke");
    const shot = await page.screenshot();
    assert.ok(shot.length > 0);
    await page.close();
  } finally {
    await browser.close();
  }
});
