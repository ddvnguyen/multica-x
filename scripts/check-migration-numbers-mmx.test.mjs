import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

import {
  DEFAULT_BASE,
  findCrossDirectoryDuplicates,
  summarizeMmx,
} from "./check-migration-numbers-mmx.mjs";

const script = fileURLToPath(new URL("./check-migration-numbers-mmx.mjs", import.meta.url));

function makeRepo(t) {
  const dir = mkdtempSync(join(tmpdir(), "mmx-migration-numbers-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const env = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "CI test",
    GIT_AUTHOR_EMAIL: "ci@example.invalid",
    GIT_COMMITTER_NAME: "CI test",
    GIT_COMMITTER_EMAIL: "ci@example.invalid",
  };
  delete env.GITHUB_ACTIONS;

  const git = (...args) =>
    execFileSync("git", args, { cwd: dir, env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  const upstreamDir = join(dir, "server", "migrations");
  const forkDir = join(dir, "server", "migrations", "fork");
  mkdirSync(forkDir, { recursive: true });

  const addMigration = (targetDir, stem) => {
    writeFileSync(join(targetDir, `${stem}.up.sql`), `-- ${stem}\n`);
    writeFileSync(join(targetDir, `${stem}.down.sql`), `-- ${stem}\n`);
  };
  const run = (args = [], extraEnv = {}) =>
    spawnSync("node", [script, ...args], { cwd: dir, env: { ...env, ...extraEnv }, encoding: "utf8" });

  git("init", "-b", "multica-moct");
  addMigration(upstreamDir, "900_upstream_base");
  addMigration(forkDir, "950_fork_base");
  git("add", ".");
  git("commit", "-m", "base");

  return { dir, git, upstreamDir, forkDir, addMigration, run };
}

test("DEFAULT_BASE is origin/multica-moct", () => {
  assert.equal(DEFAULT_BASE, "origin/multica-moct");
});

test("findCrossDirectoryDuplicates detects shared stems across directories", () => {
  const dups = findCrossDirectoryDuplicates([
    { dir: "server/migrations", stems: ["900_shared", "901_upstream_only"] },
    { dir: "server/migrations/fork", stems: ["900_shared", "901_fork_only"] },
  ]);
  assert.deepEqual(dups, [
    {
      stem: "900_shared",
      directories: ["server/migrations", "server/migrations/fork"],
      files: [
        "server/migrations/900_shared.up.sql",
        "server/migrations/fork/900_shared.up.sql",
      ],
    },
  ]);
});

test("summarizeMmx reports clean, per-dir collisions, and cross-directory duplicates", () => {
  assert.equal(
    summarizeMmx(
      {
        directories: [
          { dir: "server/migrations", collisions: [] },
          { dir: "server/migrations/fork", collisions: [] },
        ],
        crossDirectoryDuplicates: [],
      },
      "origin/multica-moct",
    ),
    "Migration numbers are free on origin/multica-moct",
  );

  assert.equal(
    summarizeMmx(
      {
        directories: [
          { dir: "server/migrations", collisions: [] },
          { dir: "server/migrations/fork", collisions: [{ number: 951 }] },
        ],
        crossDirectoryDuplicates: [{ stem: "952_dup" }],
      },
      "origin/multica-moct",
    ),
    "server/migrations/fork: Migration 951 is already taken; renumber above the highest on origin/multica-moct; Duplicate migration stem across directories: 952_dup",
  );
});

test("separate number series across upstream and fork do not collide", (t) => {
  const { git, upstreamDir, forkDir, addMigration, run } = makeRepo(t);

  git("checkout", "-b", "feature");
  addMigration(upstreamDir, "901_upstream_change");
  addMigration(forkDir, "901_fork_change");
  git("add", ".");
  git("commit", "-m", "same number, different stems and directories");

  const res = run(["--base", "multica-moct", "--json"]);
  assert.equal(res.status, 0);
  const parsed = JSON.parse(res.stdout);
  assert.deepEqual(parsed.added, [
    "server/migrations/901_upstream_change",
    "server/migrations/fork/901_fork_change",
  ]);
  assert.deepEqual(parsed.collisions, []);
  assert.deepEqual(parsed.crossDirectoryDuplicates, []);
  assert.equal(parsed.summary, "Migration numbers are free on multica-moct");
});

test("catches collisions in server/migrations", (t) => {
  const { git, upstreamDir, addMigration, run } = makeRepo(t);

  git("checkout", "-b", "feature");
  addMigration(upstreamDir, "901_feature_up");
  git("add", ".");
  git("commit", "-m", "feature upstream migration");

  git("checkout", "multica-moct");
  addMigration(upstreamDir, "901_other_up");
  git("add", ".");
  git("commit", "-m", "other upstream migration");

  git("checkout", "feature");
  const res = run(["--base", "multica-moct", "--json"]);
  assert.equal(res.status, 1);
  const parsed = JSON.parse(res.stdout);
  assert.equal(parsed.collisions.length, 1);
  assert.equal(parsed.collisions[0].dir, "server/migrations");
  assert.equal(parsed.collisions[0].file, "server/migrations/901_feature_up.up.sql");
  assert.equal(parsed.collisions[0].suggestedNumber, 902);
});

test("catches collisions in server/migrations/fork and emits GitHub Actions annotation", (t) => {
  const { git, forkDir, addMigration, run } = makeRepo(t);

  git("checkout", "-b", "feature");
  addMigration(forkDir, "951_feature_fork");
  git("add", ".");
  git("commit", "-m", "feature fork migration");

  git("checkout", "multica-moct");
  addMigration(forkDir, "951_other_fork");
  git("add", ".");
  git("commit", "-m", "other fork migration");

  git("checkout", "feature");
  const ciRes = run(["--base", "multica-moct"], { GITHUB_ACTIONS: "true" });
  assert.equal(ciRes.status, 1);
  assert.match(
    ciRes.stdout,
    /::error file=server\/migrations\/fork\/951_feature_fork\.up\.sql::server\/migrations\/fork\/951_feature_fork uses migration number 951, already taken by 951_other_fork; renumber it to 952/,
  );

  for (const direction of ["up", "down"]) {
    renameSync(
      join(forkDir, `951_feature_fork.${direction}.sql`),
      join(forkDir, `952_feature_fork.${direction}.sql`),
    );
  }
  git("add", "-A");
  git("commit", "-m", "renumber fork migration");
  const fixed = run(["--base", "multica-moct", "--json"]);
  assert.equal(fixed.status, 0);
  assert.deepEqual(JSON.parse(fixed.stdout).added, ["server/migrations/fork/952_feature_fork"]);
});

test("catches duplicate cross-directory stems", (t) => {
  const { git, upstreamDir, forkDir, addMigration, run } = makeRepo(t);

  git("checkout", "-b", "feature");
  addMigration(upstreamDir, "960_same_stem");
  addMigration(forkDir, "960_same_stem");
  git("add", ".");
  git("commit", "-m", "duplicate stem across dirs");

  const res = run(["--base", "multica-moct", "--json"]);
  assert.equal(res.status, 1);
  const parsed = JSON.parse(res.stdout);
  assert.deepEqual(parsed.collisions, []);
  assert.equal(parsed.crossDirectoryDuplicates.length, 1);
  assert.equal(parsed.crossDirectoryDuplicates[0].stem, "960_same_stem");
  assert.deepEqual(parsed.crossDirectoryDuplicates[0].directories, [
    "server/migrations",
    "server/migrations/fork",
  ]);
});

test("exits 2 on invalid refs", (t) => {
  const { run } = makeRepo(t);
  const res = run(["--base", "missing-ref"]);
  assert.equal(res.status, 2);
});
