#!/usr/bin/env node
// Fails when a new fork migration alters a table created by an upstream
// migration. Existing offenders are grandfathered by explicit list (M-1315).
//
// Usage:
//   node scripts/check-fork-migration-guard.mjs [--fork-dir <dir>] [--upstream-dir <dir>] [--json]
//
// Exit codes: 0 ok, 1 violation, 2 could not run.

import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const DEFAULT_UPSTREAM_DIR = "server/migrations";
export const DEFAULT_FORK_DIR = "server/migrations/fork";

// Existing fork migrations that alter upstream-created tables. Do not add new
// entries; move MMX state to MMX-owned tables instead (fork-and-upstream.md).
export const GRANDFATHERED_UPSTREAM_ALTER_FILES = new Set([
  "865_runtime_profile_add_freebuff.up.sql",
  "869_agent_task_queue_blocked.up.sql",
  "870_project_settings.up.sql",
  "871_workspace_account.up.sql",
  "872_task_supplement_mode.up.sql",
  "886_issue_workflow_continue_unfinished.up.sql",
  "895_runtime_profile_fork_union.up.sql",
  "898_agent_use_tiers.up.sql",
  "900_task_tier_explicit.up.sql",
  "903_model_tier_roles.up.sql",
  "908_model_tier_members.up.sql",
  "914_drop_tier_role_vocabulary.up.sql",
  "915_agent_role_subtype.up.sql",
  "926_agent_type_conversion.up.sql",
  "933_agent_runtime_session_policy.up.sql",
  "935_agent_trusted_automation.up.sql",
  "936_task_step_telemetry.up.sql",
  "938_feedback_report_fields.up.sql",
  "951_agent_runtime_host_telemetry.up.sql",
  "954_agent_task_queue_warm_resume.up.sql",
  "983_runtime_profile_source_profile.up.sql",
  "994_drop_workspace_account_fks.up.sql",
  // Architect exception (M-1378 plan v2, Owner-approved): only widens the
  // fork-owned agent_subtype_check / subtype column added by 915; no new column.
  "1019_agent_external_subtype.up.sql",
]);

function listUpSql(dir) {
  return readdirSync(dir)
    .filter((name) => name.endsWith(".up.sql"))
    .sort();
}

function readSql(dir, name) {
  return readFileSync(join(dir, name), "utf8");
}

export function collectCreatedTables(dir) {
  const tables = new Set();
  for (const name of listUpSql(dir)) {
    const sql = readSql(dir, name);
    for (const m of sql.matchAll(/^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"?[a-zA-Z_][a-zA-Z0-9_]*"?\.)?"?([a-zA-Z_][a-zA-Z0-9_]*)/gim)) {
      tables.add(m[1].toLowerCase());
    }
  }
  return tables;
}

export function collectAlteredTables(sql) {
  const tables = [];
  for (const m of sql.matchAll(/^\s*ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:"?[a-zA-Z_][a-zA-Z0-9_]*"?\.)?"?([a-zA-Z_][a-zA-Z0-9_]*)/gim)) {
    tables.push(m[1].toLowerCase());
  }
  return tables;
}

export function evaluateForkMigrationGuard({ upstreamDir, forkDir, grandfathered = GRANDFATHERED_UPSTREAM_ALTER_FILES }) {
  const upstreamTables = collectCreatedTables(upstreamDir);
  const forkTables = collectCreatedTables(forkDir);
  const violations = [];
  const grandfatheredHits = [];

  for (const name of listUpSql(forkDir)) {
    const altered = collectAlteredTables(readSql(forkDir, name));
    const bad = altered.filter((t) => upstreamTables.has(t) && !forkTables.has(t));
    if (bad.length === 0) continue;
    const uniqueBad = [...new Set(bad)];
    if (grandfathered.has(name)) {
      grandfatheredHits.push({ file: name, tables: uniqueBad });
      continue;
    }
    violations.push({
      file: name,
      tables: uniqueBad,
      message: `${name} alters upstream-created table(s): ${uniqueBad.join(", ")}. New MMX state must go in MMX-owned fork tables (docs/moct-x/fork-and-upstream.md).`,
    });
  }

  return {
    ok: violations.length === 0,
    violations,
    grandfatheredHits,
    upstreamTableCount: upstreamTables.size,
    forkTableCount: forkTables.size,
  };
}

function parseArgs(argv) {
  const opts = { upstreamDir: DEFAULT_UPSTREAM_DIR, forkDir: DEFAULT_FORK_DIR, json: false };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--upstream-dir") opts.upstreamDir = argv[++i];
    else if (arg === "--fork-dir") opts.forkDir = argv[++i];
    else if (arg === "--json") opts.json = true;
    else throw new Error(`unknown argument: ${arg}`);
  }
  return opts;
}

function main(argv) {
  const opts = parseArgs(argv);
  const result = evaluateForkMigrationGuard({
    upstreamDir: resolve(opts.upstreamDir),
    forkDir: resolve(opts.forkDir),
  });
  if (opts.json) {
    console.log(JSON.stringify(result, null, 2));
  } else if (result.ok) {
    console.log(
      `Fork migration guard OK: ${result.grandfatheredHits.length} grandfathered upstream-table ALTER(s), no new violations (${result.upstreamTableCount} upstream tables, ${result.forkTableCount} fork tables scanned).`,
    );
  } else {
    console.error("Fork migration guard FAILED:");
    for (const v of result.violations) console.error(`  - ${v.message}`);
    console.error("Do not ALTER upstream tables from fork migrations; create an MMX-owned table in server/migrations/fork/ instead.");
  }
  return result.ok ? 0 : 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    process.exitCode = main(process.argv.slice(2));
  } catch (error) {
    console.error(`Fork migration guard could not run: ${error.message}`);
    process.exitCode = 2;
  }
}
