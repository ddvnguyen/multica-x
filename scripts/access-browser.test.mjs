import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { mkdtemp, mkdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  installAccessRoute,
  loadChromium,
  loadGrant,
  parseGrantHeaders,
  routeHeaders,
  sanitizeAccessFilename,
} from "./access-browser.mjs";

const GRANT = {
  host: "localhost",
  headers: {
    "CF-Access-Client-Id": "cid-1",
    "CF-Access-Client-Secret": "sec-1",
  },
};

test("routeHeaders adds grant headers only on the exact granted host", () => {
  const headers = routeHeaders("http://localhost:8080/path", {}, GRANT);
  assert.equal(headers["CF-Access-Client-Id"], "cid-1");
  assert.equal(headers["CF-Access-Client-Secret"], "sec-1");
});

test("routeHeaders adds no grant headers on subdomains or other hosts", () => {
  for (const url of [
    "http://sub.localhost/path",
    "http://127.0.0.1/path",
    "http://example.test/path",
  ]) {
    const headers = routeHeaders(url, {}, GRANT);
    assert.equal(headers["CF-Access-Client-Id"], undefined, url);
    assert.equal(headers["CF-Access-Client-Secret"], undefined, url);
  }
});

test("routeHeaders matches host case-insensitively and ignores a trailing dot", () => {
  const headers = routeHeaders("http://LOCALHOST.:8080/path", {}, GRANT);
  assert.equal(headers["CF-Access-Client-Id"], "cid-1");
});

test("routeHeaders strips grant headers already present on non-granted requests", () => {
  // Redirect hop to another host: credentials must not follow.
  const headers = routeHeaders(
    "http://127.0.0.1/final",
    {
      "CF-Access-Client-Id": "cid-1",
      "cf-access-client-secret": "sec-1",
      Accept: "text/html",
    },
    GRANT,
  );
  assert.deepEqual(headers, { Accept: "text/html" });
});

test("routeHeaders preserves unrelated headers on the granted host", () => {
  const headers = routeHeaders(
    "http://localhost/path",
    { "CF-Access-Client-Id": "stale", Cookie: "a=b" },
    GRANT,
  );
  assert.equal(headers["CF-Access-Client-Id"], "cid-1");
  assert.equal(headers.Cookie, "a=b");
});

test("routeHeaders strips grant headers for unparseable URLs", () => {
  const headers = routeHeaders("not a url", { "CF-Access-Client-Id": "cid-1" }, GRANT);
  assert.deepEqual(headers, {});
});

test("routeHeaders does not attach grant headers over plaintext non-loopback hosts", () => {
  const grant = {
    host: "example.com",
    headers: {
      "CF-Access-Client-Id": "cid-1",
      "CF-Access-Client-Secret": "sec-1",
    },
  };
  const headers = routeHeaders(
    "http://example.com/path",
    { "CF-Access-Client-Id": "stale", Accept: "text/html" },
    grant,
  );
  assert.deepEqual(headers, { Accept: "text/html" });
});

test("routeHeaders still attaches grant headers over https and loopback http", () => {
  const grant = {
    host: "example.com",
    headers: {
      "CF-Access-Client-Id": "cid-1",
      "CF-Access-Client-Secret": "sec-1",
    },
  };
  const httpsHeaders = routeHeaders("https://example.com/path", {}, grant);
  assert.equal(httpsHeaders["CF-Access-Client-Id"], "cid-1");
  const loopbackGrant = {
    host: "localhost",
    headers: {
      "CF-Access-Client-Id": "cid-1",
      "CF-Access-Client-Secret": "sec-1",
    },
  };
  const httpHeaders = routeHeaders("http://localhost/path", {}, loopbackGrant);
  assert.equal(httpHeaders["CF-Access-Client-Id"], "cid-1");
});

test("parseGrantHeaders requires both CF-Access headers", () => {
  assert.deepEqual(
    parseGrantHeaders("CF-Access-Client-Id: cid-1\nCF-Access-Client-Secret: sec-1\n"),
    GRANT.headers,
  );
  assert.throws(() => parseGrantHeaders("CF-Access-Client-Id: cid-1\n"), /missing/);
  assert.throws(
    () => parseGrantHeaders("CF-Access-Client-Id: \nCF-Access-Client-Secret: sec-1\n"),
    /empty/,
  );
});

test("sanitizeAccessFilename matches the Go CLI naming", () => {
  assert.equal(sanitizeAccessFilename("ALPHA.Example.Test."), "alpha.example.test");
  assert.equal(sanitizeAccessFilename("a/b c"), "a_b_c");
  assert.equal(sanitizeAccessFilename(""), "host");
});

async function writeGrant(accessDir, { host, expiresAt, headers }) {
  await mkdir(accessDir, { recursive: true });
  await writeFile(
    join(accessDir, sanitizeAccessFilename(host) + ".json"),
    JSON.stringify({ host, expires_at: expiresAt, grant_id: "g-1", client_id: "cid-1" }),
  );
  await writeFile(join(accessDir, sanitizeAccessFilename(host) + ".headers"), headers);
}

const VALID_HEADERS = "CF-Access-Client-Id: cid-1\nCF-Access-Client-Secret: sec-1\n";

test("loadGrant returns headers for a live matching grant", async () => {
  const dir = await mkdtemp(join(tmpdir(), "access-browser-test-"));
  const future = new Date(Date.now() + 3600_000).toISOString();
  await writeGrant(dir, { host: "localhost", expiresAt: future, headers: VALID_HEADERS });
  const grant = await loadGrant(dir, "LOCALHOST.");
  assert.equal(grant.host, "localhost");
  assert.deepEqual(grant.headers, GRANT.headers);
});

test("loadGrant refuses expired, mismatched, and missing grants", async () => {
  const dir = await mkdtemp(join(tmpdir(), "access-browser-test-"));
  const past = new Date(Date.now() - 1000).toISOString();
  await writeGrant(dir, { host: "localhost", expiresAt: past, headers: VALID_HEADERS });
  await assert.rejects(loadGrant(dir, "localhost"), /expired/);

  const future = new Date(Date.now() + 3600_000).toISOString();
  await writeGrant(dir, { host: "other.test", expiresAt: future, headers: VALID_HEADERS });
  await mkdir(join(dir, "sub"), { recursive: true });
  await writeFile(
    join(dir, "localhost.json"),
    JSON.stringify({ host: "other.test", expires_at: future }),
  );
  await assert.rejects(loadGrant(dir, "localhost"), /does not match/);
  await assert.rejects(loadGrant(dir, "missing.test"), /no local access grant/);
});

function listen(server) {
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => resolve(server.address().port));
  });
}

test(
  "browser sends grant headers only to the granted host, including after redirects",
  { timeout: 120000 },
  async (t) => {
    const seen = { granted: [], target: [] };
    let targetPort;
    const target = createServer((req, res) => {
      seen.target.push({
        url: req.url,
        clientId: req.headers["cf-access-client-id"],
        clientSecret: req.headers["cf-access-client-secret"],
      });
      res.end("final-ok");
    });
    const granted = createServer((req, res) => {
      seen.granted.push({
        url: req.url,
        clientId: req.headers["cf-access-client-id"],
        clientSecret: req.headers["cf-access-client-secret"],
      });
      if (req.url === "/start") {
        res.writeHead(302, { Location: "http://127.0.0.1:" + targetPort + "/final" });
        res.end();
        return;
      }
      res.end("granted-ok");
    });
    try {
      targetPort = await listen(target);
      const grantedPort = await listen(granted);
      let chromium;
      let browser;
      try {
        chromium = await loadChromium();
        browser = await chromium.launch({
          headless: true,
          executablePath: process.env.ACCESS_BROWSER_EXECUTABLE_PATH || undefined,
        });
      } catch (err) {
        t.skip("browser unavailable: " + err.message);
        return;
      }
      try {
        const context = await browser.newContext();
        await installAccessRoute(context, GRANT);
        const page = await context.newPage();
        await page.goto("http://localhost:" + grantedPort + "/start", {
          waitUntil: "load",
          timeout: 30000,
        });
        const text = await page.evaluate(() => document.body?.innerText ?? "");
        assert.equal(text, "final-ok");
      } finally {
        await browser.close();
      }
      assert.equal(seen.granted.length, 1);
      assert.equal(seen.granted[0].clientId, "cid-1");
      assert.equal(seen.granted[0].clientSecret, "sec-1");
      assert.equal(seen.target.length, 1);
      assert.equal(seen.target[0].url, "/final");
      assert.equal(seen.target[0].clientId, undefined);
      assert.equal(seen.target[0].clientSecret, undefined);
    } finally {
      target.close();
      granted.close();
    }
  },
);
