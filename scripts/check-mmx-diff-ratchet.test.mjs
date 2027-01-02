import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";
import {
  evaluateBaselineRaise,
  evaluateRatchet,
  evaluateUpstreamLocaleFiles,
  parseNumstat,
} from "./check-mmx-diff-ratchet.mjs";

const script = resolve(import.meta.dirname, "check-mmx-diff-ratchet.mjs");

test("parseNumstat reads text and binary rows", () => {
  const rows = parseNumstat("3\t1\tserver/a.go\n-\t-\tassets/logo.png\n\n");
  assert.deepEqual(rows, [
    { path: "server/a.go", binary: false, added: 3, deleted: 1 },
    { path: "assets/logo.png", binary: true, added: 0, deleted: 0 },
  ]);
});

test("evaluateRatchet counts only files that exist upstream", () => {
  const rows = parseNumstat(
    [
      "10\t2\tserver/upstream.go",
      "5\t0\tserver/mmx_new.go", // fork-only file: ignored
      "1\t1\tdocs/FORK-MODULES.md", // fork-only file: ignored
      "-\t-\tassets/upstream.png",
    ].join("\n"),
  );
  const result = evaluateRatchet({
    baseFiles: ["server/upstream.go", "assets/upstream.png"],
    rows,
    baseline: { modified_files: 2, changed_lines: 12 },
  });
  assert.equal(result.modifiedFiles, 2);
  assert.equal(result.changedLines, 12);
  assert.equal(result.ok, true);
});

test("evaluateRatchet fails when files or lines exceed the baseline", () => {
  const rows = parseNumstat("10\t5\tserver/upstream.go\n1\t0\tserver/other.go");

  const lines = evaluateRatchet({
    baseFiles: ["server/upstream.go"],
    rows,
    baseline: { modified_files: 1, changed_lines: 15 },
  });
  assert.equal(lines.ok, true);

  const grownLines = evaluateRatchet({
    baseFiles: ["server/upstream.go"],
    rows,
    baseline: { modified_files: 1, changed_lines: 14 },
  });
  assert.equal(grownLines.ok, false);
  assert.equal(grownLines.violations.length, 1);
  assert.match(grownLines.violations[0], /changed lines in upstream files grew/);

  const grownFiles = evaluateRatchet({
    baseFiles: ["server/upstream.go", "server/other.go"],
    rows,
    baseline: { modified_files: 1, changed_lines: 16 },
  });
  assert.equal(grownFiles.ok, false);
  assert.equal(grownFiles.violations.length, 1);
  assert.match(grownFiles.violations[0], /modified upstream files grew/);
});

test("evaluateRatchet allows the diff to shrink", () => {
  const rows = parseNumstat("3\t0\tserver/quiet.go");
  const result = evaluateRatchet({
    baseFiles: ["server/quiet.go"],
    rows,
    baseline: { modified_files: 5, changed_lines: 100 },
  });
  assert.equal(result.ok, true);
  assert.equal(result.modifiedFiles, 1);
  assert.equal(result.changedLines, 3);
});

function git(cwd, args) {
  const out = spawnSync("git", args, { cwd, encoding: "utf8" });
  assert.equal(out.status, 0, out.stderr);
  return out.stdout.trim();
}

test("CLI records a baseline and rejects growth on later commits", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-ratchet-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  git(root, ["init", "-q"]);
  git(root, ["config", "user.email", "test@example.com"]);
  git(root, ["config", "user.name", "Test"]);
  writeFileSync(join(root, "upstream.txt"), "one\ntwo\n");
  writeFileSync(join(root, "fork.txt"), "fork\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream base"]);
  const base = git(root, ["rev-parse", "HEAD"]);

  writeFileSync(join(root, "upstream.txt"), "one\ntwo\nthree\n");
  writeFileSync(join(root, "fork-new.txt"), "new\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "fork change"]);

  const baseline = join(root, "baseline.json");
  const write = spawnSync(process.execPath, [script, "--base", base, "--baseline", baseline, "--write-baseline"], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(write.status, 0, write.stderr);
  assert.deepEqual(JSON.parse(readFileSync(baseline, "utf8")).modified_files, 1);
  assert.deepEqual(JSON.parse(readFileSync(baseline, "utf8")).changed_lines, 1);

  const pass = spawnSync(process.execPath, [script, "--base", base, "--baseline", baseline], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(pass.stdout, /Fork diff ratchet OK/);

  writeFileSync(join(root, "upstream.txt"), "one\ntwo\nthree\nfour\nfive\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "grow diff"]);

  const fail = spawnSync(process.execPath, [script, "--base", base, "--baseline", baseline], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(fail.status, 1, fail.stdout);
  assert.match(fail.stderr, /changed lines in upstream files grew/);
});

test("evaluateBaselineRaise fails when baseline numbers are raised without waiver", () => {
  const base = { upstream_base: "abc", modified_files: 10, changed_lines: 100 };
  const raisedFiles = { upstream_base: "abc", modified_files: 11, changed_lines: 100 };
  const raisedLines = { upstream_base: "abc", modified_files: 10, changed_lines: 101 };

  const noRaise = evaluateBaselineRaise({ current: base, base, waiver: undefined });
  assert.equal(noRaise.ok, true);
  assert.equal(noRaise.raised, false);

  const files = evaluateBaselineRaise({ current: raisedFiles, base, waiver: undefined });
  assert.equal(files.ok, false);
  assert.equal(files.raised, true);
  assert.match(files.violations[0], /modified_files raised above base branch/);
  assert.match(files.violations[1], /waiver/);

  const lines = evaluateBaselineRaise({ current: raisedLines, base, waiver: {} });
  assert.equal(lines.ok, false);
  assert.match(lines.violations[0], /changed_lines raised above base branch/);
});

test("evaluateBaselineRaise accepts a valid waiver and rejects bad approver", () => {
  const base = { upstream_base: "abc", modified_files: 10, changed_lines: 100 };
  const current = { upstream_base: "abc", modified_files: 12, changed_lines: 130 };

  const okOwner = evaluateBaselineRaise({
    current,
    base,
    waiver: { reason: "necessary", approver: "Owner", link: "https://github.com/ddvnguyen/multica-x/pull/1" },
  });
  assert.equal(okOwner.ok, true);
  assert.equal(okOwner.waived, true);

  const okArc = evaluateBaselineRaise({
    current,
    base,
    waiver: { reason: "necessary", approver: "Claude Arc", link: "https://github.com/ddvnguyen/multica-x/pull/2" },
  });
  assert.equal(okArc.ok, true);

  const badApprover = evaluateBaselineRaise({
    current,
    base,
    waiver: { reason: "necessary", approver: "Engineer", link: "https://github.com/ddvnguyen/multica-x/pull/3" },
  });
  assert.equal(badApprover.ok, false);
  assert.match(badApprover.violations.join("\n"), /approver/);

  const missingLink = evaluateBaselineRaise({
    current,
    base,
    waiver: { reason: "necessary", approver: "Owner", link: "" },
  });
  assert.equal(missingLink.ok, false);
});

test("evaluateBaselineRaise exempts upstream_base change (upstream sync)", () => {
  const base = { upstream_base: "abc", modified_files: 10, changed_lines: 100 };
  const current = { upstream_base: "def", modified_files: 999, changed_lines: 9999 };
  const result = evaluateBaselineRaise({ current, base, waiver: undefined });
  assert.equal(result.ok, true);
  assert.equal(result.raised, true);
  assert.equal(result.exempt, true);
});

test("CLI rejects baseline raise above base ref without waiver, allows with waiver", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-ratchet-raise-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  git(root, ["init", "-q"]);
  git(root, ["config", "user.email", "test@example.com"]);
  git(root, ["config", "user.name", "Test"]);
  writeFileSync(join(root, "upstream.txt"), "one\ntwo\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream base"]);
  const base = git(root, ["rev-parse", "HEAD"]);

  // baseline on base branch: 1 file / 1 line
  const baseline = {
    upstream_base: base,
    upstream_tag: "v0.17.4",
    modified_files: 1,
    changed_lines: 1,
    note: "n",
  };
  writeFileSync(join(root, "baseline.json"), JSON.stringify(baseline, null, 2) + "\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "baseline on base"]);

  // feature branch raises baseline without waiver
  git(root, ["checkout", "-q", "-b", "feature"]);
  const raised = { ...baseline, modified_files: 2, changed_lines: 5 };
  writeFileSync(join(root, "baseline.json"), JSON.stringify(raised, null, 2) + "\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "raise baseline"]);
  // working tree matches raised baseline (diff is still 0 so ratchet itself passes)
  writeFileSync(join(root, "upstream.txt"), "one\ntwo\n");

  const fail = spawnSync(process.execPath, [script, "--base", base, "--baseline", "baseline.json", "--baseline-base-ref", "master"], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(fail.status, 1, fail.stdout + fail.stderr);
  assert.match(fail.stderr, /baseline-raise guard FAILED/);
  assert.match(fail.stderr, /modified_files raised above base branch/);

  // add a valid waiver
  const waived = { ...raised, waiver: { reason: "needed", approver: "Owner", link: "https://github.com/ddvnguyen/multica-x/pull/99" } };
  writeFileSync(join(root, "baseline.json"), JSON.stringify(waived, null, 2) + "\n");
  const pass = spawnSync(process.execPath, [script, "--base", base, "--baseline", "baseline.json", "--baseline-base-ref", "master"], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(pass.status, 0, pass.stderr);
  assert.match(pass.stdout, /waiver validated/);
});

test("CLI allows baseline raise when upstream_base changes (upstream sync)", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-ratchet-sync-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  git(root, ["init", "-q"]);
  git(root, ["config", "user.email", "test@example.com"]);
  git(root, ["config", "user.name", "Test"]);
  // upstream v1
  writeFileSync(join(root, "upstream.txt"), "one\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream v1"]);
  const base1 = git(root, ["rev-parse", "HEAD"]);
  writeFileSync(join(root, "baseline.json"), JSON.stringify({ upstream_base: base1, modified_files: 1, changed_lines: 1, note: "n" }, null, 2) + "\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "baseline v1"]);

  // upstream v2 (new base)
  git(root, ["checkout", "-q", "-b", "sync"]);
  writeFileSync(join(root, "upstream.txt"), "one\ntwo\nthree\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream v2"]);
  const base2 = git(root, ["rev-parse", "HEAD"]);
  // sync updates baseline to new upstream_base and numbers (raised vs base branch)
  writeFileSync(join(root, "baseline.json"), JSON.stringify({ upstream_base: base2, modified_files: 5, changed_lines: 50, note: "n" }, null, 2) + "\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "sync baseline"]);

  // compare against master (which has old baseline) - should be exempt because upstream_base changed
  const pass = spawnSync(process.execPath, [script, "--base", base2, "--baseline", "baseline.json", "--baseline-base-ref", "master"], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(pass.status, 0, pass.stderr + pass.stdout);
  assert.match(pass.stdout, /upstream sync/);
});

test("evaluateBaselineRaise rejects a waiver inherited from the base branch", () => {
  const waiver = { reason: "earlier PR", approver: "Owner", link: "https://github.com/ddvnguyen/multica-x/pull/1" };
  const base = { upstream_base: "abc", modified_files: 10, changed_lines: 100, waiver };
  const result = evaluateBaselineRaise({ current: { ...base, changed_lines: 600 }, base, waiver: { ...waiver } });
  assert.equal(result.ok, false);
  assert.match(result.violations.join("\n"), /cannot be reused/);
});

test("CLI fails closed when the base ref cannot be resolved", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-ratchet-noref-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  git(root, ["init", "-q"]);
  git(root, ["config", "user.email", "test@example.com"]);
  git(root, ["config", "user.name", "Test"]);
  writeFileSync(join(root, "upstream.txt"), "one\n");
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream"]);
  const base = git(root, ["rev-parse", "HEAD"]);
  writeFileSync(join(root, "baseline.json"), JSON.stringify({ upstream_base: base, modified_files: 0, changed_lines: 0 }));
  const run = spawnSync(process.execPath, [script, "--base", base, "--baseline", "baseline.json", "--baseline-base-ref", "origin/missing"], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(run.status, 2, run.stdout + run.stderr);
});

test("evaluateUpstreamLocaleFiles allows fork-only locale JSON and rejects upstream edits", () => {
  const baseFiles = [
    "packages/views/locales/en/chat.json",
    "packages/views/locales/en/settings.json",
    "server/upstream.go",
  ];
  const forkOnlyRows = parseNumstat(
    [
      "5\t0\tpackages/views/locales/en/moct.json",
      "3\t0\tpackages/views/locales/en/decisions.json",
      "1\t0\tserver/upstream.go",
    ].join("\n"),
  );
  const ok = evaluateUpstreamLocaleFiles({ baseFiles, rows: forkOnlyRows });
  assert.equal(ok.ok, true);
  assert.deepEqual(ok.modified, []);

  const dirtyRows = parseNumstat(
    [
      "2\t1\tpackages/views/locales/en/chat.json",
      "1\t0\tpackages/views/locales/en/moct.json",
    ].join("\n"),
  );
  const fail = evaluateUpstreamLocaleFiles({ baseFiles, rows: dirtyRows });
  assert.equal(fail.ok, false);
  assert.deepEqual(fail.modified, ["packages/views/locales/en/chat.json"]);
  assert.match(fail.violations[0], /upstream locale JSON files modified/);
});

test("CLI rejects modified upstream locale JSON even when aggregate baseline allows it", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-ratchet-locale-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  git(root, ["init", "-q"]);
  git(root, ["config", "user.email", "test@example.com"]);
  git(root, ["config", "user.name", "Test"]);
  mkdirSync(join(root, "packages/views/locales/en"), { recursive: true });
  writeFileSync(join(root, "packages/views/locales/en/chat.json"), '{"a":"1"}\n');
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "upstream base"]);
  const base = git(root, ["rev-parse", "HEAD"]);

  writeFileSync(join(root, "packages/views/locales/en/moct.json"), '{"b":"2"}\n');
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "add fork moct.json"]);

  const baseline = join(root, "baseline.json");
  writeFileSync(baseline, JSON.stringify({ upstream_base: base, modified_files: 10, changed_lines: 100 }));
  const pass = spawnSync(process.execPath, [script, "--base", base, "--baseline", baseline], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(pass.status, 0, pass.stdout + pass.stderr);

  writeFileSync(join(root, "packages/views/locales/en/chat.json"), '{"a":"1","fork":"x"}\n');
  git(root, ["add", "."]);
  git(root, ["commit", "-q", "-m", "edit upstream chat.json"]);

  const fail = spawnSync(process.execPath, [script, "--base", base, "--baseline", baseline], {
    cwd: root,
    encoding: "utf8",
  });
  assert.equal(fail.status, 1, fail.stdout + fail.stderr);
  assert.match(fail.stderr, /Upstream locale JSON guard FAILED/);
  assert.match(fail.stderr, /packages\/views\/locales\/en\/chat\.json/);
});
