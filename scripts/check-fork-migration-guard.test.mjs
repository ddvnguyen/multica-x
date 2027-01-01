import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";
import {
  collectAlteredTables,
  collectCreatedTables,
  evaluateForkMigrationGuard,
} from "./check-fork-migration-guard.mjs";

const script = resolve(import.meta.dirname, "check-fork-migration-guard.mjs");

function write(dir, name, sql) {
  writeFileSync(join(dir, name), sql);
}

test("collectCreatedTables and collectAlteredTables parse SQL", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-mig-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  write(root, "001_a.up.sql", "CREATE TABLE users (id text);\nCREATE TABLE IF NOT EXISTS posts (id text);");
  const tables = collectCreatedTables(root);
  assert.equal(tables.has("users"), true);
  assert.equal(tables.has("posts"), true);

  const altered = collectAlteredTables("ALTER TABLE users ADD COLUMN x text;\nALTER TABLE IF EXISTS ONLY posts DROP COLUMN y;");
  assert.deepEqual(altered, ["users", "posts"]);
});

test("flags new fork migration altering an upstream-created table", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-mig-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const up = join(root, "up"); const fork = join(root, "fork");
  mkdirSync(up); mkdirSync(fork);
  write(up, "001_base.up.sql", "CREATE TABLE agent (id text);");
  write(fork, "952_new.up.sql", "ALTER TABLE agent ADD COLUMN nope text;");

  const result = evaluateForkMigrationGuard({ upstreamDir: up, forkDir: fork, grandfathered: new Set() });
  assert.equal(result.ok, false);
  assert.equal(result.violations.length, 1);
  assert.equal(result.violations[0].file, "952_new.up.sql");
  assert.deepEqual(result.violations[0].tables, ["agent"]);
});

test("grandfathers existing known offenders", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-mig-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const up = join(root, "up"); const fork = join(root, "fork");
  mkdirSync(up); mkdirSync(fork);
  write(up, "001_base.up.sql", "CREATE TABLE agent_task_queue (id text);");
  write(fork, "954_agent_task_queue_warm_resume.up.sql", "ALTER TABLE agent_task_queue ADD COLUMN is_warm_resume BOOLEAN;");

  const result = evaluateForkMigrationGuard({ upstreamDir: up, forkDir: fork });
  assert.equal(result.ok, true);
  assert.equal(result.grandfatheredHits.length, 1);
  assert.equal(result.grandfatheredHits[0].file, "954_agent_task_queue_warm_resume.up.sql");
});

test("allows fork migration altering a fork-owned table", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-mig-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const up = join(root, "up"); const fork = join(root, "fork");
  mkdirSync(up); mkdirSync(fork);
  write(up, "001_base.up.sql", "CREATE TABLE agent (id text);");
  write(fork, "900_fork.up.sql", "CREATE TABLE mmx_thing (id text);");
  write(fork, "952_new.up.sql", "ALTER TABLE mmx_thing ADD COLUMN x text;");

  const result = evaluateForkMigrationGuard({ upstreamDir: up, forkDir: fork, grandfathered: new Set() });
  assert.equal(result.ok, true);
  assert.equal(result.violations.length, 0);
});

test("CLI passes on the real repo state", () => {
  const repoRoot = resolve(import.meta.dirname, "..");
  const r = spawnSync(process.execPath, [script], { cwd: repoRoot, encoding: "utf8" });
  assert.equal(r.status, 0, r.stderr + r.stdout);
  assert.match(r.stdout, /Fork migration guard OK/);
});

test("catches quoted upstream tables and files numbered below 952", (t) => {
  const root = mkdtempSync(join(tmpdir(), "mmx-guard-quoted-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const upstreamDir = join(root, "up");
  const forkDir = join(root, "fork");
  mkdirSync(upstreamDir);
  mkdirSync(forkDir);
  writeFileSync(join(upstreamDir, "001_init.up.sql"), 'CREATE TABLE "user" (id UUID);\n');
  writeFileSync(join(forkDir, "950_x.up.sql"), 'ALTER TABLE public."user" ADD COLUMN mmx TEXT;\n');
  const result = evaluateForkMigrationGuard({ upstreamDir, forkDir, grandfathered: new Set() });
  assert.equal(result.ok, false);
  assert.deepEqual(result.violations[0].tables, ["user"]);
});
