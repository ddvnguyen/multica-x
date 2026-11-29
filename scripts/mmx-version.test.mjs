import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import {
  collect,
  datePart,
  readVersion,
  sha9Of,
  shortSha9,
  stampFor,
  timePart,
  utcLabel,
} from "./mmx-version.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const scriptPath = join(here, "mmx-version.mjs");
const repoRoot = resolve(here, "..");

function run(...args) {
  return execFileSync(process.execPath, [scriptPath, ...args], {
    cwd: repoRoot,
    encoding: "utf8",
  });
}

test("the Owner's example: 07:59Z on 29 Nov reads 26NOV29-1459 on the UTC+7 clock", () => {
  assert.equal(stampFor(new Date("2026-11-29T07:59:00Z"), "121e81d59"), "121e81d59-26NOV29-1459");
  assert.equal(datePart(new Date("2026-11-29T07:59:00Z")), "26NOV29");
  assert.equal(timePart(new Date("2026-11-29T07:59:00Z")), "1459");
  assert.equal(utcLabel(new Date("2026-11-29T07:59:00Z")), "2026-11-29T07:59Z");
});

test("a full stamp is <upstream>-<sha9>-<yyMMMDD>-<HHMM> with a capital English month", () => {
  const { stamp, version, sha } = collect({
    now: new Date("2026-11-29T07:59:00Z"),
    sha: "121e81d59",
  });
  assert.equal(sha, "121e81d59");
  assert.equal(stamp, `${version}-121e81d59-26NOV29-1459`);
  assert.match(stamp, /^\d+\.\d+\.\d+-[0-9a-f]{9}-\d{2}[A-Z]{3}\d{2}-\d{4}$/);
});

test("all twelve month abbreviations", () => {
  const months = [
    "JAN",
    "FEB",
    "MAR",
    "APR",
    "MAY",
    "JUN",
    "JUL",
    "AUG",
    "SEP",
    "OCT",
    "NOV",
    "DEC",
  ];
  for (let month = 0; month < 12; month += 1) {
    // 04:00Z is 11:00 on the same day under UTC+7, so only the month shows.
    const date = new Date(Date.UTC(2026, month, 10, 4, 0, 0));
    assert.equal(datePart(date), `26${months[month]}10`);
    assert.equal(timePart(date), "1100");
    assert.equal(stampFor(date, "abc123456"), `abc123456-26${months[month]}10-1100`);
  }
});

test("UTC+7 rolls the day over at midnight, then the month, then the year", () => {
  assert.equal(datePart(new Date("2026-10-28T16:59:59Z")), "26OCT28");
  assert.equal(timePart(new Date("2026-10-28T16:59:59Z")), "2359");
  assert.equal(datePart(new Date("2026-10-28T17:00:00Z")), "26OCT29");
  assert.equal(timePart(new Date("2026-10-28T17:00:00Z")), "0000");
  assert.equal(datePart(new Date("2026-12-31T16:59:59Z")), "26DEC31");
  assert.equal(datePart(new Date("2026-12-31T17:00:00Z")), "27JAN01");
});

test("shortSha9 takes 9 hex chars of a full SHA; sha9Of lets a 9-char or full sha through", () => {
  assert.equal(shortSha9("970DB6A2AE0B1C2D3E4F5061728394A5B6C7D8E9"), "970db6a2a");
  assert.equal(sha9Of("ABC123456"), "abc123456");
  assert.equal(sha9Of("970DB6A2AE0B1C2D3E4F5061728394A5B6C7D8E9"), "970db6a2a");
  assert.throws(() => shortSha9("abc1234"), /40-char/);
  assert.throws(() => sha9Of("abc1234"), /9-char or full/);
});

test("x.x.x comes from apps/web/package.json, nowhere else", () => {
  const file = JSON.parse(
    readFileSync(join(repoRoot, "apps/web/package.json"), "utf8"),
  );
  assert.equal(readVersion(), file.version);
  // And the CLI agrees with the file, not with a copy of it.
  const fromFile = run("--now", "2026-10-28T14:58:00Z").trim();
  assert.ok(fromFile.startsWith(`${file.version}-`));
});

test("--json carries the tooltip payload: stamp, UTC time and one 9-char sha", () => {
  const payload = JSON.parse(
    run("--json", "--now", "2026-11-29T07:59:00Z", "--sha", "abc123456").trim(),
  );
  assert.match(payload.stamp, /26NOV29-1459$/);
  assert.equal(payload.utc, "2026-11-29T07:59Z");
  assert.equal(payload.sha, "abc123456");
});

test("one SHA, one string: --from-git is stable across runs", () => {
  const first = run("--from-git").trim();
  const second = run("--from-git").trim();
  assert.equal(first, second);
  assert.match(first, /^\d+\.\d+\.\d+-[0-9a-f]{9}-\d{2}[A-Z]{3}\d{2}-\d{4}$/);
});

test("--commit equals --from-git on HEAD and reads that revision", () => {
  const head = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: repoRoot,
    encoding: "utf8",
  }).trim();
  assert.equal(run("--commit", "HEAD").trim(), run("--from-git").trim());
  assert.equal(run("--commit", head.slice(0, 9)).trim(), run("--from-git").trim());
  const payload = JSON.parse(run("--commit", "HEAD", "--json").trim());
  assert.equal(payload.sha, head.slice(0, 9).toLowerCase());
});

test("--commit peels annotated tags to the tagged commit", () => {
  const tag = "m655-probe-tag";
  try {
    execFileSync(
      "git",
      [
        "-c",
        "user.name=mmx-test",
        "-c",
        "user.email=mmx-test@example.test",
        "tag",
        "-a",
        tag,
        "-m",
        "m655 probe",
        "HEAD",
      ],
      { cwd: repoRoot, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
    );
    assert.equal(
      run("--commit", `refs/tags/${tag}`).trim(),
      run("--commit", "HEAD").trim(),
    );
  } finally {
    execFileSync("git", ["tag", "-d", tag], {
      cwd: repoRoot,
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    });
  }
});
test("--release-json carries the same stamp next to sha and ref", () => {
  const head = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: repoRoot,
    encoding: "utf8",
  }).trim();
  const line = run(
    "--release-json",
    "--ref",
    "ci",
    "--sha",
    head,
    "--now",
    "2026-11-29T08:27:00Z",
  );
  const body = JSON.parse(line);
  assert.equal(body.sha, head);
  assert.equal(body.ref, "ci");
  assert.equal(body.version, run("--from-git").trim());
  assert.match(body.builtAt, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/);
});

test("--release-json fails when the sha is not the stamped commit", () => {
  const other = "0000000000000000000000000000000000000000";
  assert.throws(
    () =>
      execFileSync(
        process.execPath,
        [scriptPath, "--release-json", "--ref", "ci", "--sha", other],
        { cwd: repoRoot, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
      ),
    /not the stamped commit/,
  );
});

test("--release-json without a ref fails loudly", () => {
  const head = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: repoRoot,
    encoding: "utf8",
  }).trim();
  assert.throws(
    () =>
      execFileSync(
        process.execPath,
        [scriptPath, "--release-json", "--sha", head],
        {
          cwd: repoRoot,
          encoding: "utf8",
          env: { ...process.env, MULTICA_X_REF: "" },
          stdio: ["ignore", "pipe", "pipe"],
        },
      ),
    /needs a ref/,
  );
});
