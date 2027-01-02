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

// Upstream release the fork last synced to (v0.17.4). This commit is an
// ancestor of multica-moct, so a CI checkout can fetch it from origin.
export const DEFAULT_UPSTREAM_BASE = "62f74502cde24882c5cced6ee8d96310112c1274";
export const DEFAULT_BASELINE = "docs/moct-x/fork-diff-baseline.json";
export const ALLOWED_WAIVER_APPROVERS = new Set(["Owner", "Claude Arc"]);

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

export const UPSTREAM_LOCALE_JSON_PREFIX = "packages/views/locales/";

export function evaluateUpstreamLocaleFiles({ baseFiles, rows }) {
  const upstream = baseFiles instanceof Set ? baseFiles : new Set(baseFiles);
  const modified = rows
    .map((row) => row.path)
    .filter(
      (path) =>
        upstream.has(path) &&
        path.startsWith(UPSTREAM_LOCALE_JSON_PREFIX) &&
        path.endsWith(".json"),
    )
    .sort();
  return {
    ok: modified.length === 0,
    modified,
    violations:
      modified.length === 0
        ? []
        : [
            `upstream locale JSON files modified (${modified.length}): ${modified.join(", ")}`,
          ],
  };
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

export function evaluateBaselineRaise({ current, base, waiver }) {
  if (!base || typeof base !== "object") return { ok: true, violations: [], raised: false, exempt: false };
  const baseFiles = Number(base.modified_files);
  const baseLines = Number(base.changed_lines);
  const curFiles = Number(current.modified_files);
  const curLines = Number(current.changed_lines);
  const filesRaised = Number.isFinite(baseFiles) && Number.isFinite(curFiles) && curFiles > baseFiles;
  const linesRaised = Number.isFinite(baseLines) && Number.isFinite(curLines) && curLines > baseLines;
  const raised = filesRaised || linesRaised;
  if (!raised) return { ok: true, violations: [], raised: false, exempt: false };

  // Upstream sync: upstream_base change is exempt.
  if (base.upstream_base && current.upstream_base && base.upstream_base !== current.upstream_base) {
    return { ok: true, violations: [], raised: true, exempt: true };
  }

  const reasons = [];
  if (filesRaised) reasons.push(`modified_files raised above base branch: ${curFiles} > ${baseFiles} (+${curFiles - baseFiles})`);
  if (linesRaised) reasons.push(`changed_lines raised above base branch: ${curLines} > ${baseLines} (+${curLines - baseLines})`);

  // A waiver already on the base branch covered an earlier PR, not this one.
  const inherited = JSON.stringify(waiver) === JSON.stringify(base.waiver);
  const w = !inherited && waiver && typeof waiver === "object" ? waiver : null;
  const reason = typeof w?.reason === "string" ? w.reason.trim() : "";
  const approver = typeof w?.approver === "string" ? w.approver.trim() : "";
  const link = typeof w?.link === "string" ? w.link.trim() : "";
  const approverOk = ALLOWED_WAIVER_APPROVERS.has(approver);
  const linkOk = /^https?:\/\/\S+/.test(link);
  if (reason && approverOk && linkOk) {
    return { ok: true, violations: [], raised: true, exempt: false, waived: true, reasons };
  }

  const missing = [];
  if (!reason) missing.push("reason");
  if (!approverOk) missing.push("approver (Owner or Claude Arc)");
  if (!linkOk) missing.push("link (https://...)");
  const violations = [
    ...reasons,
    `baseline raise requires a waiver (reason, approver Owner or Claude Arc, link) in ${"docs/moct-x/fork-diff-baseline.json"}; missing/invalid${inherited && waiver ? " (the waiver on the base branch cannot be reused)" : ""}: ${missing.join(", ")}`,
  ];
  return { ok: false, violations, raised: true, exempt: false, waived: false, reasons };
}

function git(args) {
  return execFileSync("git", args, { encoding: "utf8", maxBuffer: 512 * 1024 * 1024 });
}

function parseArgs(argv) {
  const opts = {
    base: DEFAULT_UPSTREAM_BASE,
    head: "HEAD",
    baseline: DEFAULT_BASELINE,
    baselineBaseRef: "",
    json: false,
    write: false,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--base") opts.base = argv[++i];
    else if (arg === "--head") opts.head = argv[++i];
    else if (arg === "--baseline") opts.baseline = argv[++i];
    else if (arg === "--baseline-base-ref") opts.baselineBaseRef = argv[++i];
    else if (arg === "--json") opts.json = true;
    else if (arg === "--write-baseline") opts.write = true;
    else throw new Error(`unknown argument: ${arg}`);
  }
  if (!opts.baselineBaseRef && process.env.MMX_BASELINE_BASE_REF) {
    opts.baselineBaseRef = process.env.MMX_BASELINE_BASE_REF;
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
      upstream_tag: "v0.17.4",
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
  const localeGuard = evaluateUpstreamLocaleFiles({ baseFiles, rows });

  if (!localeGuard.ok) {
    console.error("Upstream locale JSON guard FAILED:");
    for (const violation of localeGuard.violations) console.error(`  - ${violation}`);
    console.error(
      "Do not edit upstream JSON files under packages/views/locales/. Put fork-owned keys in packages/views/locales/<lang>/moct.json (see M-1314 / M-1382).",
    );
    return 1;
  }

  // Baseline-raise guard: fail when a PR raises either baseline number above
  // the base branch, unless the same PR adds a waiver, or upstream_base changed
  // (an upstream sync, which is exempt).
  if (opts.baselineBaseRef) {
    // An unresolvable ref throws (exit 2): the guard must not pass unchecked.
    // Only a baseline file that is absent on the base branch is skipped.
    git(["rev-parse", "--verify", `${opts.baselineBaseRef}^{commit}`]);
    const listed = git(["ls-tree", "--name-only", opts.baselineBaseRef, "--", opts.baseline]).trim();
    const baseBaseline = listed ? JSON.parse(git(["show", `${opts.baselineBaseRef}:${opts.baseline}`])) : null;
    if (baseBaseline) {
      const raiseResult = evaluateBaselineRaise({ current: baseline, base: baseBaseline, waiver: baseline.waiver });
      if (!raiseResult.ok) {
        console.error("Fork diff ratchet baseline-raise guard FAILED:");
        for (const violation of raiseResult.violations) console.error(`  - ${violation}`);
        return 1;
      }
      if (raiseResult.raised && raiseResult.exempt) {
        console.log("Baseline raise allowed: upstream_base changed (upstream sync).");
      } else if (raiseResult.raised && raiseResult.waived) {
        console.log("Baseline raise allowed: waiver validated.");
      }
    }
  }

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
