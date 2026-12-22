#!/usr/bin/env node
// Fork diff ratchet (M-965, S3).
//
// Measures how much the fork differs from the recorded upstream release in
// files that exist upstream:
//   - modified_files: upstream files whose content differs from the base
//   - changed_lines:  added + deleted lines across those files
// Added fork-only files are ignored: they do not create merge conflicts.
//
// Fails (exit 1) when either count grows above the recorded baseline in
// docs/moct-x/fork-diff-baseline.json. Shrinking the diff is always allowed;
// lower the baseline in the same PR that extracts a seam.
//
// Usage:
//   git fetch --no-tags --filter=blob:none origin multica-moct
//   node scripts/check-mmx-diff-ratchet.mjs [--base <rev>] [--head <rev>]
//                                           [--baseline <path>] [--json]
//                                           [--write-baseline]
//
// Exit codes: 0 within baseline, 1 grew past baseline, 2 the check could not run.

import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

// Upstream release the fork last synced to (v0.17.0, M-1068). This commit is an
// ancestor of multica-moct, so a CI checkout can fetch it from origin.
export const DEFAULT_UPSTREAM_BASE = "1d0a81802feb37dd60091fd7c365a6035c1ed99e";
export const DEFAULT_BASELINE = "docs/moct-x/fork-diff-baseline.json";

export function parseNumstat(output) {
  const rows = [];
  for (const line of output.split("\n")) {
    if (!line.trim()) continue;
    const parts = line.split("\t");
    if (parts.length < 3) continue;
    const added = parts[0];
    const deleted = parts[1];
    // A path containing a tab would arrive quoted; none exist in this repo.
    const path = parts.slice(2).join("\t");
    const binary = added === "-" && deleted === "-";
    rows.push({
      path,
      binary,
      added: binary ? 0 : Number(added),
      deleted: binary ? 0 : Number(deleted),
    });
  }
  return rows;
}

export function evaluateRatchet({ baseFiles, rows, baseline }) {
  const upstream = baseFiles instanceof Set ? baseFiles : new Set(baseFiles);
  let modifiedFiles = 0;
  let changedLines = 0;
  const files = [];
  for (const row of rows) {
    if (!upstream.has(row.path)) continue;
    modifiedFiles += 1;
    const lines = row.added + row.deleted;
    changedLines += lines;
    files.push({ path: row.path, added: row.added, deleted: row.deleted, changed_lines: lines });
  }
  const violations = [];
  if (typeof baseline.modified_files === "number" && modifiedFiles > baseline.modified_files) {
    violations.push(
      `modified upstream files grew: ${modifiedFiles} > baseline ${baseline.modified_files} (+${modifiedFiles - baseline.modified_files})`,
    );
  }
  if (typeof baseline.changed_lines === "number" && changedLines > baseline.changed_lines) {
    violations.push(
      `changed lines in upstream files grew: ${changedLines} > baseline ${baseline.changed_lines} (+${changedLines - baseline.changed_lines})`,
    );
  }
  files.sort((a, b) => b.changed_lines - a.changed_lines || a.path.localeCompare(b.path));
  return { ok: violations.length === 0, modifiedFiles, changedLines, files, violations };
}

function git(args) {
  return execFileSync("git", args, { encoding: "utf8", maxBuffer: 512 * 1024 * 1024 });
}

function parseArgs(argv) {
  const opts = {
    base: DEFAULT_UPSTREAM_BASE,
    head: "HEAD",
    baseline: DEFAULT_BASELINE,
    json: false,
    write: false,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--base") opts.base = argv[++i];
    else if (arg === "--head") opts.head = argv[++i];
    else if (arg === "--baseline") opts.baseline = argv[++i];
    else if (arg === "--json") opts.json = true;
    else if (arg === "--write-baseline") opts.write = true;
    else throw new Error(`unknown argument: ${arg}`);
  }
  return opts;
}

function main(argv) {
  const opts = parseArgs(argv);
  const baseSha = git(["rev-parse", "--verify", `${opts.base}^{commit}`]).trim();
  const headSha = git(["rev-parse", "--verify", `${opts.head}^{commit}`]).trim();
  const baseFiles = git(["ls-tree", "-r", "--name-only", baseSha]).split("\n").filter(Boolean);
  const rows = parseNumstat(git(["diff", "--numstat", "--no-renames", baseSha, headSha]));
  const result = evaluateRatchet({ baseFiles, rows, baseline: { modified_files: Infinity, changed_lines: Infinity } });

  if (opts.write) {
    const baseline = {
      upstream_base: baseSha,
      upstream_tag: "v0.17.0",
      modified_files: result.modifiedFiles,
      changed_lines: result.changedLines,
      note: "Recorded by scripts/check-mmx-diff-ratchet.mjs --write-baseline. Lower this when a seam extraction shrinks the fork diff; never raise it.",
    };
    writeFileSync(resolve(opts.baseline), `${JSON.stringify(baseline, null, 2)}\n`);
    console.log(`Recorded baseline in ${opts.baseline}: ${result.modifiedFiles} files, ${result.changedLines} lines`);
    return 0;
  }

  let baseline;
  try {
    baseline = JSON.parse(readFileSync(resolve(opts.baseline), "utf8"));
  } catch (error) {
    console.error(`Cannot read baseline ${opts.baseline}: ${error.message}`);
    return 2;
  }
  if (baseline.upstream_base && baseline.upstream_base !== baseSha) {
    console.error(
      `Baseline ${opts.baseline} was recorded against ${baseline.upstream_base}, but --base resolved to ${baseSha}. Update the baseline with --write-baseline after an upstream sync.`,
    );
    return 2;
  }
  const checked = evaluateRatchet({ baseFiles, rows, baseline });
  if (opts.json) {
    console.log(JSON.stringify({ upstream_base: baseSha, head: headSha, baseline, ...checked, files: checked.files.slice(0, 20) }, null, 2));
  } else if (checked.ok) {
    console.log(
      `Fork diff ratchet OK: ${checked.modifiedFiles} modified upstream files (baseline ${baseline.modified_files}), ${checked.changedLines} changed lines (baseline ${baseline.changed_lines}).`,
    );
  } else {
    console.error("Fork diff ratchet FAILED:");
    for (const violation of checked.violations) console.error(`  - ${violation}`);
    console.error("Largest upstream files changed:");
    for (const file of checked.files.slice(0, 15)) {
      console.error(`  ${String(file.changed_lines).padStart(6)}  ${file.path}`);
    }
    console.error(
      "Move MMX code out of upstream files into fork-owned *_mmx.go / queries/mmx_*.sql / packages/core/api/mmx/ modules (see docs/moct-x/FORK-MODULES.md).",
    );
  }
  return checked.ok ? 0 : 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    process.exitCode = main(process.argv.slice(2));
  } catch (error) {
    console.error(`Fork diff ratchet could not run: ${error.message}`);
    process.exitCode = 2;
  }
}
