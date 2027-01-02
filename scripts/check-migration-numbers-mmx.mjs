#!/usr/bin/env node
// Fork-owned migration-number check covering both upstream (server/migrations/)
// and fork (server/migrations/fork/) migration directories, plus cross-directory
// stem uniqueness matching TestMigrationStemsAreUniqueAcrossDirectories.
//
// Upstream scripts/check-migration-numbers.mjs and .github/workflows/migration-numbers.yml
// stay untouched to preserve zero fork-diff ratchet headroom.
//
// Usage:
//   git fetch origin multica-moct
//   node scripts/check-migration-numbers-mmx.mjs [--base origin/multica-moct] [--head HEAD] [--json]
//
// Exit codes: 0 ok, 1 collision or cross-directory duplicate stem, 2 check could not run.

import { execFileSync } from "node:child_process";
import { pathToFileURL } from "node:url";

import { findMigrationCollisions, summarize } from "./check-migration-numbers.mjs";

export const DEFAULT_BASE = "origin/multica-moct";
export const MIGRATION_DIRS = ["server/migrations", "server/migrations/fork"];

function mergedStems({ base, head, mergeBase }) {
  const headStems = new Set(head);
  const mergeBaseStems = new Set(mergeBase);
  const added = [...headStems].filter((stem) => !mergeBaseStems.has(stem));
  const deleted = new Set([...mergeBaseStems].filter((stem) => !headStems.has(stem)));
  return [...new Set([...base.filter((stem) => !deleted.has(stem)), ...added])].sort();
}

// Mirrors TestMigrationStemsAreUniqueAcrossDirectories in
// server/internal/migrations/migrations_lint_test.go: schema_migrations
// records the full stem, so the same stem in both directories is invalid.
export function findCrossDirectoryDuplicates(dirStems) {
  const dirsByStem = new Map();
  for (const { dir, stems } of dirStems) {
    for (const stem of stems) {
      const dirs = dirsByStem.get(stem) ?? [];
      if (!dirs.includes(dir)) dirs.push(dir);
      dirsByStem.set(stem, dirs);
    }
  }

  const duplicates = [];
  for (const [stem, dirs] of dirsByStem.entries()) {
    if (dirs.length < 2) continue;
    const sortedDirs = [...dirs].sort();
    duplicates.push({
      stem,
      directories: sortedDirs,
      files: sortedDirs.map((dir) => `${dir}/${stem}.up.sql`),
    });
  }
  return duplicates.sort((a, b) => a.stem.localeCompare(b.stem));
}

export function summarizeMmx({ directories, crossDirectoryDuplicates }, baseLabel) {
  const parts = [];
  for (const { dir, collisions } of directories) {
    if (collisions.length > 0) {
      parts.push(`${dir}: ${summarize(collisions, baseLabel)}`);
    }
  }
  if (crossDirectoryDuplicates.length > 0) {
    const stems = crossDirectoryDuplicates.map((d) => d.stem);
    const label = stems.length === 1 ? "stem" : "stems";
    parts.push(`Duplicate migration ${label} across directories: ${stems.join(", ")}`);
  }
  if (parts.length === 0) return summarize([], baseLabel);
  return parts.join("; ");
}

export function checkRefs({ base, head, cwd }) {
  const git = (...args) =>
    execFileSync("git", args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  const stemsAt = (ref, dir) =>
    git("ls-tree", "--name-only", ref, "--", `${dir}/`)
      .split("\n")
      .filter((path) => path.endsWith(".up.sql"))
      .map((path) => path.slice(dir.length + 1, -".up.sql".length));

  const mergeBase = git("merge-base", base, head).trim();
  const directories = [];
  const mergedByDir = [];
  const added = [];
  const collisions = [];

  for (const dir of MIGRATION_DIRS) {
    const baseStems = stemsAt(base, dir);
    const headStems = stemsAt(head, dir);
    const mergeBaseStems = stemsAt(mergeBase, dir);
    const result = findMigrationCollisions({
      base: baseStems,
      head: headStems,
      mergeBase: mergeBaseStems,
    });
    const dirCollisions = result.collisions.map((collision) => ({
      ...collision,
      dir,
      file: `${dir}/${collision.stem}.up.sql`,
    }));
    directories.push({
      dir,
      added: result.added,
      collisions: dirCollisions,
      summary: summarize(result.collisions, base),
    });
    for (const stem of result.added) added.push(`${dir}/${stem}`);
    collisions.push(...dirCollisions);
    mergedByDir.push({
      dir,
      stems: mergedStems({ base: baseStems, head: headStems, mergeBase: mergeBaseStems }),
    });
  }

  const crossDirectoryDuplicates = findCrossDirectoryDuplicates(mergedByDir);
  return {
    added: added.sort(),
    collisions,
    crossDirectoryDuplicates,
    directories,
  };
}

function readFlag(argv, name) {
  const i = argv.indexOf(name);
  return i !== -1 && argv[i + 1] ? argv[i + 1] : undefined;
}

function main(argv) {
  const base = readFlag(argv, "--base") ?? DEFAULT_BASE;
  const head = readFlag(argv, "--head") ?? "HEAD";
  const json = argv.includes("--json");

  let result;
  try {
    result = checkRefs({ base, head });
  } catch (error) {
    console.error(
      `Could not compare migrations between ${base} and ${head}: ${error.stderr?.trim() || error.message}`,
    );
    return 2;
  }

  const { added, collisions, crossDirectoryDuplicates, directories } = result;
  const summary = summarizeMmx({ directories, crossDirectoryDuplicates }, base);
  const hasIssues = collisions.length > 0 || crossDirectoryDuplicates.length > 0;

  if (json) {
    console.log(
      JSON.stringify({
        base,
        head,
        added,
        collisions,
        crossDirectoryDuplicates,
        directories,
        summary,
      }),
    );
    return hasIssues ? 1 : 0;
  }

  if (added.length === 0 && !hasIssues) {
    console.log(`No migrations added against ${base}.`);
    return 0;
  }
  if (!hasIssues) {
    console.log(`${added.length} added migration(s) are free across all migration directories on ${base}.`);
    return 0;
  }

  for (const { dir, stem, number, conflictsWith, suggestedNumber } of collisions) {
    const owners = conflictsWith
      .map((other) => (other.addedByHead ? `${other.stem} (also added here)` : other.stem))
      .join(", ");
    const message = `${dir}/${stem} uses migration number ${number}, already taken by ${owners}; renumber it to ${suggestedNumber}`;
    console.log(
      process.env.GITHUB_ACTIONS
        ? `::error file=${dir}/${stem}.up.sql::${message}`
        : `  ${message}`,
    );
  }

  for (const { stem, directories: dupDirs, files } of crossDirectoryDuplicates) {
    const message = `migration stem ${stem} exists in both ${dupDirs.join(" and ")}`;
    if (process.env.GITHUB_ACTIONS) {
      for (const file of files) {
        console.log(`::error file=${file}::${message}`);
      }
    } else {
      console.log(`  ${message}`);
    }
  }

  console.error(
    [
      "",
      `${collisions.length} migration number collision(s) and ${crossDirectoryDuplicates.length} cross-directory duplicate stem(s) found against ${base}.`,
      "Rename both the .up.sql and .down.sql files (and any references to the version),",
      `then fetch ${base} again and rerun this check before merging.`,
    ].join("\n"),
  );
  return 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exit(main(process.argv.slice(2)));
}
