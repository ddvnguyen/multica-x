import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";
import { evaluateRatchet, parseNumstat } from "./check-mmx-diff-ratchet.mjs";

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
