#!/usr/bin/env node
// Daemon version-parity gate (M-1291).
//
// Verifies that every daemon host runs the same CLI build and the same
// run-lease configuration before a fleet rollout is called delivered. The
// daemon stamps its effective run-lease durations into runtime metadata
// (`run_lease_slice`, `run_lease_grace`) at registration (see
// server/internal/handler/run_lease_mmx.go); this script reads them back via
// `multica runtime list --output json` and fails on any drift.
//
// Drift is reported for: a host missing online runtimes, mixed CLI SHAs within
// a host, lease durations absent / unparseable / differing within a host or
// across hosts, a --expect-grace mismatch, and (with --contains) a host whose
// deployed short SHA is not a descendant of the given revision.
//
// Exit codes: 0 parity, 1 drift found, 2 the check could not run (bad args,
// CLI failure, git failure).
//
// Usage:
//   node scripts/daemon-parity.mjs [--hosts h1,h2,h3] [--expect-grace 15m]
//                                  [--contains <sha>] [--repo <path>]
//                                  [--cli <path>] [--json]
//
// Hosts default to the fleet (override with DAEMON_PARITY_HOSTS); the CLI
// defaults to $MULTICA_CLI_PATH or "multica" and runs on this host, reporting
// every runtime in the workspace with its custom_name as the host identity.

import { spawnSync } from "node:child_process";
import { realpathSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const DEFAULT_HOSTS = ["00-ddv-server", "02-xiaomi12s-server", "03-flip5-server"];
export const LEASE_KEYS = ["run_lease_slice", "run_lease_grace"];
export const DEFAULT_REPO = resolve(dirname(fileURLToPath(import.meta.url)), "..");

const USAGE = `Usage: node scripts/daemon-parity.mjs [--hosts h1,h2,h3] [--expect-grace <dur>] [--contains <sha>] [--repo <path>] [--cli <path>] [--json]

Exits 0 on parity, 1 on drift, 2 when the check could not run.`;

// parseGoDuration converts a Go duration string (time.ParseDuration dialect:
// "30m0s", "1.5h", "250ms", "0") to whole nanoseconds. Throws on anything Go
// rejects. The trailing regex is sticky so a partial match never passes for a
// full one: every character must be consumed by a signed component or a bare 0.
export function parseGoDuration(input) {
  const raw = String(input).trim();
  if (raw === "") throw new Error("empty duration");
  // Go allows a leading sign and a bare "0"; otherwise the value must be a
  // sequence of number+unit components. The sticky scan tiles the body exactly,
  // so "15m30" or "15x" are rejected the way time.ParseDuration rejects them.
  const UNITS = { ns: 1, us: 1e3, "µs": 1e3, "μs": 1e3, ms: 1e6, s: 1e9, m: 60e9, h: 3600e9 };
  let body = raw;
  let sign = 1;
  if (body.startsWith("-")) {
    sign = -1;
    body = body.slice(1);
  } else if (body.startsWith("+")) {
    body = body.slice(1);
  }
  if (body === "0") return 0;
  if (body === "") throw new Error(`invalid Go duration: ${JSON.stringify(raw)}`);
  const re = /(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/uy;
  let total = 0;
  let pos = 0;
  while (pos < body.length) {
    re.lastIndex = pos;
    const m = re.exec(body);
    if (!m) throw new Error(`invalid Go duration: ${JSON.stringify(raw)}`);
    total += Number(m[1]) * UNITS[m[2]];
    pos = re.lastIndex;
  }
  return sign * total;
}

// extractCliSha pulls the commit SHA segment out of a CLI version string such
// as "0.17.4-11c3c2842b-26DEC30-1318". The SHA segment is the first
// hyphen-delimited part that looks like a hex commit (7-40 chars); uppercase
// date segments like "26DEC30" never match. Returns null when there is none.
export function extractCliSha(cliVersion) {
  if (typeof cliVersion !== "string") return null;
  for (const part of cliVersion.split("-")) {
    if (/^[0-9a-f]{7,40}$/.test(part)) return part;
  }
  return null;
}

// parseArgs validates CLI options. Unknown flags or missing values throw.
export function parseArgs(argv) {
  const opts = {
    hosts: null,
    expectGrace: null,
    expectGraceNS: null,
    contains: null,
    repo: DEFAULT_REPO,
    cli: process.env.MULTICA_CLI_PATH || "multica",
    json: false,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--hosts") opts.hosts = argv[++i];
    else if (arg === "--expect-grace") opts.expectGrace = argv[++i];
    else if (arg === "--contains") opts.contains = argv[++i];
    else if (arg === "--repo") opts.repo = argv[++i];
    else if (arg === "--cli") opts.cli = argv[++i];
    else if (arg === "--json") opts.json = true;
    else if (arg === "--help" || arg === "-h") opts.help = true;
    else throw new Error(`unknown argument: ${arg}`);
  }
  for (const [name, value] of [
    ["--hosts", opts.hosts],
    ["--expect-grace", opts.expectGrace],
    ["--contains", opts.contains],
    ["--repo", opts.repo],
    ["--cli", opts.cli],
  ]) {
    if (value === undefined || String(value).trim() === "") {
      throw new Error(`${name} requires a value`);
    }
  }
  opts.hostList = (opts.hosts || process.env.DAEMON_PARITY_HOSTS || DEFAULT_HOSTS.join(","))
    .split(",")
    .map((h) => h.trim())
    .filter(Boolean);
  if (opts.hostList.length === 0) throw new Error("no hosts given");
  if (opts.expectGrace !== null) {
    try {
      opts.expectGraceNS = parseGoDuration(opts.expectGrace);
    } catch (error) {
      throw new Error(`--expect-grace ${error.message}`);
    }
  }
  return opts;
}

// listRuntimes runs `cli runtime list --output json` and returns the runtime
// array. Accepts a plain JSON array or a {runtimes:[...]} envelope.
export function listRuntimes(cli) {
  const run = spawnSync(cli, ["runtime", "list", "--output", "json"], {
    encoding: "utf8",
    timeout: 120_000,
    maxBuffer: 256 * 1024 * 1024,
  });
  if (run.error) throw new Error(`cannot run CLI ${cli}: ${run.error.message}`);
  if (run.status !== 0) {
    const detail = (run.stderr || run.stdout || "").trim().slice(0, 400);
    throw new Error(`CLI "${cli}" runtime list exited ${run.status}${detail ? `: ${detail}` : ""}`);
  }
  let payload;
  try {
    payload = JSON.parse(run.stdout);
  } catch (error) {
    throw new Error(`CLI "${cli}" runtime list did not return JSON: ${error.message}`);
  }
  const runtimes = Array.isArray(payload) ? payload : payload && payload.runtimes;
  if (!Array.isArray(runtimes)) throw new Error(`CLI "${cli}" runtime list returned no runtimes array`);
  return runtimes;
}

// gitAncestorCheck returns a check function answering whether `sha` is an
// ancestor of (or equal to) `candidate` in the repository at repoDir.
export function gitAncestorCheck(repoDir) {
  return (sha, candidate) => {
    const run = spawnSync("git", ["-C", repoDir, "merge-base", "--is-ancestor", sha, candidate], {
      encoding: "utf8",
      timeout: 60_000,
    });
    if (run.status === 0) return true;
    if (run.status === 1) return false;
    const detail = (run.stderr || "").trim().slice(0, 300);
    throw new Error(`git merge-base --is-ancestor ${sha} ${candidate} failed${detail ? `: ${detail}` : ""}`);
  };
}

class ParityError extends Error {}

// evaluateParity compares per-host runtime data and returns
// {ok, hosts, ignored, findings, report}. findings are drift lines; hosts and
// ignored carry per-host summaries for the stdout report.
//
// opts: { hosts: string[], expectGraceNS: number|null, contains: string|null,
//         containsCheck: ((sha, candidate) => boolean)|null }
export function evaluateParity(runtimes, opts) {
  const findings = [];
  const hostReport = [];
  const byHost = new Map();
  let unplaced = 0;
  for (const runtime of runtimes) {
    const name = typeof runtime.custom_name === "string" ? runtime.custom_name.trim() : "";
    if (!name) {
      unplaced += 1; // runtime without a host identity cannot be placed
      continue;
    }
    if (!byHost.has(name)) byHost.set(name, []);
    byHost.get(name).push(runtime);
  }
  if (unplaced > 0) {
    findings.push(`${unplaced} runtime(s) report no custom_name and cannot be placed on a host`);
  }

  const leaseSets = []; // one {slice, grace} per expected host that reported values
  const shas = []; // one short SHA per expected host that reported one

  for (const host of opts.hosts || []) {
    const rows = byHost.get(host) || [];
    const online = rows.filter((r) => r.status === "online");
    if (online.length === 0) {
      findings.push(`host ${host}: no online runtimes (${rows.length} row(s), need ≥1 online)`);
      hostReport.push({ host, status: "missing" });
      continue;
    }
    const entry = { host, status: "ok", runtimes: online.length, cli_versions: [], shas: [] };

    // CLI version / SHA consistency within the host.
    const versions = [...new Set(online.map((r) => r.metadata && r.metadata.cli_version).filter(Boolean))];
    if (versions.length === 0) {
      findings.push(`host ${host}: online runtimes report no metadata.cli_version`);
    } else if (versions.length > 1) {
      findings.push(`host ${host}: mixed cli_version across runtimes: ${versions.join(" | ")}`);
    }
    for (const version of versions) {
      const sha = extractCliSha(version);
      entry.cli_versions.push(version);
      if (sha) entry.shas.push(sha);
      if (!sha) findings.push(`host ${host}: cannot extract a commit SHA from cli_version ${version}`);
    }
    const distinctShas = [...new Set(entry.shas)];
    if (distinctShas.length > 1) {
      findings.push(`host ${host}: mixed CLI SHAs across runtimes: ${distinctShas.join(" | ")}`);
    }
    if (distinctShas.length === 1) shas.push({ host, sha: distinctShas[0] });

    // Run-lease metadata consistency within the host. Distinct raw values are
    // compared by parsed duration, so "15m" and "15m0s" agree while "15m" and
    // "20m" are drift.
    const leaseValues = {};
    for (const key of LEASE_KEYS) {
      const raws = new Map(); // raw value -> [runtime names]
      for (const runtime of online) {
        const meta = runtime.metadata || {};
        const raw = meta[key];
        if (raw === undefined || raw === null || String(raw).trim() === "") continue;
        const value = String(raw).trim();
        if (!raws.has(value)) raws.set(value, []);
        raws.get(value).push(typeof runtime.name === "string" ? runtime.name : "runtime");
      }
      if (raws.size === 0) {
        findings.push(`host ${host}: runtimes report no ${key} (daemon too old to stamp lease config)`);
        continue;
      }
      const parsed = [];
      for (const [raw, names] of raws) {
        try {
          parsed.push({ raw, names, ns: parseGoDuration(raw) });
        } catch {
          findings.push(`host ${host}: ${key} is not a valid Go duration: ${JSON.stringify(raw)} (${names.length} runtime(s))`);
        }
      }
      if (parsed.length === 0) continue;
      const byNs = new Map(); // nanoseconds -> parsed entries
      for (const entry of parsed) {
        if (!byNs.has(entry.ns)) byNs.set(entry.ns, []);
        byNs.get(entry.ns).push(entry);
      }
      if (byNs.size > 1) {
        const detail = parsed.map((entry) => `${entry.raw} (${entry.names.length} runtime(s))`).join(" vs ");
        findings.push(`host ${host}: inconsistent ${key}: ${detail}`);
      } else {
        const [ns, group] = [...byNs.entries()][0];
        leaseValues[key] = { raw: group[0].raw, ns };
      }
    }
    if (Object.keys(leaseValues).length > 0) leaseSets.push({ host, leaseValues });
    hostReport.push(entry);
  }

  // Lease consistency across hosts.
  for (const key of LEASE_KEYS) {
    const byValue = new Map();
    for (const { host, leaseValues } of leaseSets) {
      if (!(key in leaseValues)) continue;
      const { raw, ns } = leaseValues[key];
      if (!byValue.has(ns)) byValue.set(ns, []);
      byValue.get(ns).push({ host, raw });
    }
    if (byValue.size > 1) {
      const detail = [...byValue.entries()]
        .map(([ns, entries]) => `${entries.map((e) => `${e.host}=${e.raw}`).join(", ")} (${ns}ns)`)
        .join(" vs ");
      findings.push(`${key} differs across hosts: ${detail}`);
    }
  }

  // Optional expected grace.
  if (opts.expectGraceNS !== null && opts.expectGraceNS !== undefined) {
    for (const { host, leaseValues } of leaseSets) {
      if (!("run_lease_grace" in leaseValues)) continue; // absence already reported
      const { raw, ns } = leaseValues.run_lease_grace;
      if (ns !== opts.expectGraceNS) {
        findings.push(`host ${host}: run_lease_grace is ${raw}, expected ${opts.expectGraceRaw || `${opts.expectGraceNS}ns`}`);
      }
    }
  }

  // --contains: every host SHA must be <sha> or a descendant.
  if (opts.contains && opts.containsCheck) {
    for (const { host, sha } of shas) {
      let descendant;
      try {
        descendant = opts.containsCheck(opts.contains, sha);
      } catch (error) {
        throw new ParityError(`cannot verify --contains for host ${host}: ${error.message}`);
      }
      if (!descendant) {
        findings.push(`host ${host}: deployed ${sha} does not contain ${opts.contains} (not a descendant)`);
      }
    }
  }

  // Runtimes on hosts outside the expected fleet are reported as ignored.
  const ignored = [];
  for (const [host, rows] of byHost) {
    if ((opts.hosts || []).includes(host)) continue;
    ignored.push({ host, runtimes: rows.length });
  }

  return { ok: findings.length === 0, findings, hosts: hostReport, ignored };
}

function summarizeHosts(hostReport) {
  const parts = [];
  for (const entry of hostReport) {
    if (entry.status === "missing") {
      parts.push(`${entry.host}: MISSING`);
      continue;
    }
    const shas = [...new Set(entry.shas)].join(",") || "?";
    parts.push(`${entry.host}: ${entry.runtimes} online, sha ${shas}, cli ${entry.cli_versions.join(",") || "?"}`);
  }
  return parts.join("; ");
}

function main(argv) {
  let opts;
  try {
    opts = parseArgs(argv);
  } catch (error) {
    console.error(`daemon-parity: ${error.message}`);
    console.error(USAGE);
    return 2;
  }
  if (opts.help) {
    console.log(USAGE);
    return 0;
  }

  let runtimes;
  try {
    runtimes = listRuntimes(opts.cli);
  } catch (error) {
    console.error(`daemon-parity: ${error.message}`);
    return 2;
  }

  let containsCheck = null;
  if (opts.contains) {
    try {
      containsCheck = gitAncestorCheck(opts.repo);
    } catch (error) {
      console.error(`daemon-parity: cannot set up --contains check: ${error.message}`);
      return 2;
    }
  }

  let result;
  try {
    // Pass the parsed host array explicitly: opts.hosts is the raw CLI string.
    result = evaluateParity(runtimes, {
      hosts: opts.hostList,
      expectGraceNS: opts.expectGraceNS,
      expectGraceRaw: opts.expectGrace,
      contains: opts.contains,
      containsCheck,
    });
  } catch (error) {
    if (error instanceof ParityError) {
      console.error(`daemon-parity: ${error.message}`);
      return 2;
    }
    throw error;
  }

  if (opts.json) {
    console.log(JSON.stringify({ ok: result.ok, hosts: result.hosts, ignored: result.ignored, findings: result.findings }, null, 2));
  } else if (result.ok) {
    console.log(`Daemon parity OK across ${opts.hostList.length} host(s): ${summarizeHosts(result.hosts)}`);
  } else {
    console.log(`Daemon parity report: ${summarizeHosts(result.hosts)}`);
    if (result.ignored.length > 0) {
      console.log(`(ignored runtimes on non-fleet hosts: ${result.ignored.map((i) => `${i.host} (${i.runtimes})`).join(", ")})`);
    }
    console.error("Daemon parity FAILED — drift found:");
    for (const finding of result.findings) console.error(`  - ${finding}`);
  }
  return result.ok ? 0 : 1;
}

// realpath: import.meta.url is symlink-resolved but argv[1] is not, and a
// mismatch would skip main() and exit 0, which reads as parity.
if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  try {
    process.exitCode = main(process.argv.slice(2));
  } catch (error) {
    console.error(`daemon-parity could not run: ${error.message}`);
    process.exitCode = 2;
  }
}