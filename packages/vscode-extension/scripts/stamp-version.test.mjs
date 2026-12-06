import assert from "node:assert/strict";
import test from "node:test";
import { readUpstream, stampVersion } from "./stamp-version.mjs";

test("the Owner's example: 07:59Z on 29 Nov reads 26NOV29-1459 on the UTC+7 clock", () => {
  assert.equal(stampVersion(new Date("2026-11-29T07:59:00Z"), "0.14.1"), "0.14.1-26NOV29-1459");
});

test("the stamp follows <upstream>-<YYMMMDD>-<HHMM> with no SHA", () => {
  assert.match(stampVersion(new Date("2026-12-06T07:59:00Z"), "0.14.1"), /^0\.14\.1-\d{2}[A-Z]{3}\d{2}-\d{4}$/);
  assert.equal(stampVersion(new Date("2026-12-06T07:59:00Z"), "0.14.1"), "0.14.1-26DEC06-1459");
});

test("the upstream version is the single source in apps/web/package.json", () => {
  assert.match(readUpstream(), /^\d+\.\d+\.\d+$/);
});
