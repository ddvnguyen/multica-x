#!/usr/bin/env node
// Stamp the VSIX version at package time, nothing committed (M-743 slice 4).
//
// The extension and the web footer show the same release: `<upstream from
// apps/web/package.json>-<YYMMMDD>-<HHMM>` on the UTC+7 clock, e.g.
// `0.14.1-26DEC06-1459`. The full MMX tag (with the short SHA) is shown in
// About and the Output log. Month names do not sort as semver prerelease
// text, so install and rollback use `--force`; nothing relies on "newer wins".
//
// Usage (run from packages/vscode-extension):
//   node scripts/stamp-version.mjs              → prints the stamped version
//   node scripts/stamp-version.mjs --json       → {"version","stamp","upstream"}
//   node scripts/stamp-version.mjs --apply      → rewrite package.json in place
//   node scripts/stamp-version.mjs --restore <orig>
//     → write <orig> back to package.json (package.sh runs this on exit)
//
// Plain Node, no dependencies — mirrors scripts/mmx-version.mjs's clock.

import { readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const packageDir = resolve(here, "..");
const repoRoot = resolve(packageDir, "..", "..");

function parseArgs(argv) {
  const opts = { apply: false, json: false, restore: null, now: null };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    switch (arg) {
      case "--apply":
        opts.apply = true;
        break;
      case "--json":
        opts.json = true;
        break;
      case "--restore":
        opts.restore = argv[(i += 1)];
        if (typeof opts.restore !== "string" || opts.restore === "") {
          throw new Error("--restore needs the original version");
        }
        break;
      case "--now": {
        const now = new Date(argv[(i += 1)]);
        if (Number.isNaN(now.getTime())) throw new Error("--now needs an ISO date");
        opts.now = now;
        break;
      }
      case "--help":
      case "-h":
        opts.help = true;
        break;
      default:
        throw new Error(`unknown flag: ${arg}`);
    }
  }
  return opts;
}

const MONTHS = [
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

/** UTC+7 (Asia/Ho_Chi_Minh) has no DST: a fixed offset is the whole truth. */
const UTC7_MS = 7 * 60 * 60 * 1000;

function pad2(n) {
  return String(n).padStart(2, "0");
}

export function stampVersion(now = new Date(), upstream = readUpstream()) {
  const local = new Date(now.getTime() + UTC7_MS);
  const yy = pad2(local.getUTCFullYear()).slice(-2);
  const date = `${yy}${MONTHS[local.getUTCMonth()]}${pad2(local.getUTCDate())}`;
  const time = `${pad2(local.getUTCHours())}${pad2(local.getUTCMinutes())}`;
  return `${upstream}-${date}-${time}`;
}

export function readUpstream(root = repoRoot) {
  const raw = JSON.parse(readFileSync(resolve(root, "apps", "web", "package.json"), "utf8"));
  const version = typeof raw?.version === "string" ? raw.version : "";
  if (!/^\d+\.\d+\.\d+$/.test(version)) {
    throw new Error(`apps/web/package.json: expected version "x.x.x", got ${JSON.stringify(raw?.version)}`);
  }
  return version;
}

function main(argv) {
  let opts;
  try {
    opts = parseArgs(argv);
  } catch (cause) {
    process.stderr.write(`${cause.message}\n`);
    return 2;
  }
  if (opts.help) {
    process.stdout.write(
      `usage: stamp-version.mjs [--apply] [--json] [--restore ORIG] [--now ISO]${"\n"}`,
    );
    return 0;
  }
  try {
    if (opts.restore !== null) {
      const path = resolve(packageDir, "package.json");
      const manifest = JSON.parse(readFileSync(path, "utf8"));
      manifest.version = opts.restore;
      writeFileSync(path, `${JSON.stringify(manifest, null, 2)}\n`);
      return 0;
    }
    const upstream = readUpstream();
    const version = stampVersion(opts.now ?? new Date(), upstream);
    if (opts.apply) {
      const path = resolve(packageDir, "package.json");
      const manifest = JSON.parse(readFileSync(path, "utf8"));
      manifest.version = version;
      writeFileSync(path, `${JSON.stringify(manifest, null, 2)}\n`);
    }
    if (opts.json) {
      process.stdout.write(`${JSON.stringify({ version, stamp: version, upstream })}\n`);
    } else {
      process.stdout.write(`${version}\n`);
    }
    return 0;
  } catch (cause) {
    process.stderr.write(`${cause.message}${sep}\n`);
    return 1;
  }
}

const invoked = process.argv[1] ? resolve(process.argv[1]) : "";
if (invoked === fileURLToPath(import.meta.url)) {
  process.exitCode = main(process.argv.slice(2));
}
