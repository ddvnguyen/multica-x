import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";

import {
  DEFAULT_HOSTS,
  evaluateParity,
  extractCliSha,
  parseArgs,
  parseGoDuration,
} from "./daemon-parity.mjs";

const script = resolve(import.meta.dirname, "daemon-parity.mjs");

const SHA = "11c3c2842b";
const VERSION = `0.17.4-${SHA}-26DEC30-1318`;

function makeRoot(t) {
  const root = mkdtempSync(join(tmpdir(), "daemon-parity-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  return root;
}

// evaluateParity opts without a --contains check.
function parityOpts(overrides = {}) {
  return { hosts: [], expectGraceNS: null, contains: null, containsCheck: null, ...overrides };
}

function runtimeRow(customName, extra = {}) {
  const { metadata: metaOverride, ...rest } = extra;
  return {
    custom_name: customName,
    status: "online",
    ...rest,
    metadata: {
      cli_version: VERSION,
      run_lease_slice: "30m0s",
      run_lease_grace: "15m0s",
      ...metaOverride,
    },
  };
}

// ---------------------------------------------------------------------------
// parseGoDuration
// ---------------------------------------------------------------------------

test("parseGoDuration converts Go duration strings to nanoseconds", () => {
  assert.equal(parseGoDuration("30m0s"), 1800e9);
  assert.equal(parseGoDuration("1.5h"), 5400e9);
  assert.equal(parseGoDuration("250ms"), 250e6);
  assert.equal(parseGoDuration("0"), 0);
  assert.equal(parseGoDuration("-5m"), -300e9);
  assert.equal(parseGoDuration("+10s"), 10e9);
  assert.equal(parseGoDuration("1h30m"), 5400e9);
  assert.equal(parseGoDuration("100ns"), 100);
  assert.equal(parseGoDuration("1us"), 1e3);
  assert.equal(parseGoDuration("1µs"), 1e3);
  assert.equal(parseGoDuration("1μs"), 1e3);
  assert.equal(parseGoDuration(" 30m0s "), 1800e9);
});

test("parseGoDuration rejects what time.ParseDuration rejects", () => {
  for (const bad of ["", "15m30", "15x", "abc", "h", "-", "+", "1.5", "30 m", "1e3s"]) {
    assert.throws(() => parseGoDuration(bad), /invalid Go duration|empty duration/, `expected throw for ${JSON.stringify(bad)}`);
  }
});

// ---------------------------------------------------------------------------
// extractCliSha
// ---------------------------------------------------------------------------

test("extractCliSha pulls the SHA segment out of a CLI version string", () => {
  assert.equal(extractCliSha("0.17.4-11c3c2842b-26DEC30-1318"), SHA);
  assert.equal(extractCliSha("0.17.4-1664c5c4c-26DEC29-0445"), "1664c5c4c");
  assert.equal(extractCliSha("abcdef1"), "abcdef1");
  assert.equal(
    extractCliSha("0.17.4-deadbeefdeadbeefdeadbeefdeadbeefdeadbeef-26DEC30-1318"),
    "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
  );
});

test("extractCliSha returns null when no hex SHA segment exists", () => {
  assert.equal(extractCliSha("0.17.4"), null);
  assert.equal(extractCliSha("no-sha-here"), null);
  assert.equal(extractCliSha(null), null);
  assert.equal(extractCliSha(42), null);
  // 41 hex chars exceeds the 40-char SHA window.
  assert.equal(extractCliSha(`0.1.0-${"a".repeat(41)}-x`), null);
});

// ---------------------------------------------------------------------------
// evaluateParity
// ---------------------------------------------------------------------------

test("evaluateParity passes when every host matches", () => {
  const runtimes = [
    runtimeRow("00-ddv-server"),
    runtimeRow("00-ddv-server"),
    runtimeRow("02-xiaomi12s-server"),
    runtimeRow("03-flip5-server"),
  ];
  const result = evaluateParity(runtimes, parityOpts({ hosts: DEFAULT_HOSTS }));
  assert.equal(result.ok, true);
  assert.deepEqual(result.findings, []);
  assert.deepEqual(result.hosts.map((h) => [h.host, h.status, h.runtimes, h.shas[0]]), [
    ["00-ddv-server", "ok", 2, SHA],
    ["02-xiaomi12s-server", "ok", 1, SHA],
    ["03-flip5-server", "ok", 1, SHA],
  ]);
});

test("evaluateParity flags mixed CLI SHAs within a host", () => {
  const runtimes = [
    runtimeRow("00-ddv-server"),
    runtimeRow("00-ddv-server", { metadata: { cli_version: "0.17.4-abcdef12345-26DEC30-1318" } }),
    runtimeRow("02-xiaomi12s-server"),
  ];
  const result = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server", "02-xiaomi12s-server"] }));
  assert.equal(result.ok, false);
  assert.ok(result.findings.some((f) => f.includes("host 00-ddv-server") && f.includes("mixed CLI SHAs")));
  assert.ok(result.findings.some((f) => f.includes("host 00-ddv-server") && f.includes("mixed cli_version")));
});

test("evaluateParity flags a host with no online runtimes", () => {
  const runtimes = [runtimeRow("00-ddv-server")];
  const result = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server", "03-flip5-server"] }));
  assert.equal(result.ok, false);
  assert.ok(result.findings.some((f) => f.includes("host 03-flip5-server") && f.includes("no online runtimes (0 row(s)")));
  assert.equal(result.hosts.find((h) => h.host === "03-flip5-server").status, "missing");

  const offlineOnly = evaluateParity(
    [runtimeRow("00-ddv-server"), runtimeRow("03-flip5-server", { status: "offline" })],
    parityOpts({ hosts: ["00-ddv-server", "03-flip5-server"] }),
  );
  assert.equal(offlineOnly.ok, false);
  assert.ok(offlineOnly.findings.some((f) => f.includes("host 03-flip5-server") && f.includes("no online runtimes (1 row(s)")));
});

test("evaluateParity flags lease drift within a host but tolerates textual variants", () => {
  const drift = evaluateParity(
    [
      runtimeRow("00-ddv-server"),
      runtimeRow("00-ddv-server", { metadata: { run_lease_grace: "20m0s" } }),
    ],
    parityOpts({ hosts: ["00-ddv-server"] }),
  );
  assert.equal(drift.ok, false);
  assert.ok(drift.findings.some((f) => f.includes("host 00-ddv-server") && f.includes("inconsistent run_lease_grace")));

  // "15m" and "15m0s" parse to the same duration.
  const variant = evaluateParity(
    [runtimeRow("00-ddv-server"), runtimeRow("00-ddv-server", { metadata: { run_lease_grace: "15m" } })],
    parityOpts({ hosts: ["00-ddv-server"] }),
  );
  assert.equal(variant.ok, true);
  assert.deepEqual(variant.findings, []);
});

test("evaluateParity flags lease absent or unparseable", () => {
  const absent = evaluateParity(
    [{ custom_name: "00-ddv-server", status: "online", metadata: { cli_version: VERSION } }],
    parityOpts({ hosts: ["00-ddv-server"] }),
  );
  assert.equal(absent.ok, false);
  assert.ok(absent.findings.some((f) => f.includes("report no run_lease_slice")));
  assert.ok(absent.findings.some((f) => f.includes("report no run_lease_grace")));

  const unparseable = evaluateParity(
    [runtimeRow("00-ddv-server", { metadata: { run_lease_grace: "banana" } })],
    parityOpts({ hosts: ["00-ddv-server"] }),
  );
  assert.equal(unparseable.ok, false);
  assert.ok(unparseable.findings.some((f) => f.includes("run_lease_grace") && f.includes("is not a valid Go duration")));
});

test("evaluateParity flags cross-host grace drift", () => {
  const result = evaluateParity(
    [runtimeRow("00-ddv-server"), runtimeRow("02-xiaomi12s-server", { metadata: { run_lease_slice: "20m0s" } })],
    parityOpts({ hosts: ["00-ddv-server", "02-xiaomi12s-server"] }),
  );
  assert.equal(result.ok, false);
  assert.ok(result.findings.some((f) => f.includes("run_lease_slice differs across hosts")));
});

test("evaluateParity enforces --expect-grace", () => {
  const runtimes = [runtimeRow("00-ddv-server")];
  const match = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server"], expectGraceNS: parseGoDuration("15m"), expectGraceRaw: "15m" }));
  assert.equal(match.ok, true);

  const mismatch = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server"], expectGraceNS: parseGoDuration("20m"), expectGraceRaw: "20m" }));
  assert.equal(mismatch.ok, false);
  assert.ok(mismatch.findings.some((f) => f.includes("host 00-ddv-server") && f.includes("expected 20m")));
});

test("evaluateParity honors an injected --contains check", () => {
  const runtimes = [runtimeRow("00-ddv-server")];
  const ok = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server"], contains: "abc1234", containsCheck: () => true }));
  assert.equal(ok.ok, true);

  const drift = evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server"], contains: "abc1234", containsCheck: () => false }));
  assert.equal(drift.ok, false);
  assert.ok(drift.findings.some((f) => f.includes(`host 00-ddv-server`) && f.includes(`does not contain abc1234`)));

  assert.throws(
    () => evaluateParity(runtimes, parityOpts({ hosts: ["00-ddv-server"], contains: "abc1234", containsCheck: () => { throw new Error("boom"); } })),
    /cannot verify --contains/,
  );
});

test("evaluateParity flags unplaced runtimes and ignores non-fleet hosts", () => {
  const result = evaluateParity(
    [
      { status: "online", metadata: { cli_version: VERSION } }, // no custom_name
      runtimeRow("other-host"),
      runtimeRow("00-ddv-server"),
    ],
    parityOpts({ hosts: ["00-ddv-server"] }),
  );
  assert.equal(result.ok, false);
  assert.ok(result.findings.some((f) => f.includes("no custom_name")));
  assert.deepEqual(result.ignored, [{ host: "other-host", runtimes: 1 }]);
});

// ---------------------------------------------------------------------------
// parseArgs
// ---------------------------------------------------------------------------

test("parseArgs applies fleet defaults", () => {
  const opts = parseArgs([]);
  assert.deepEqual(opts.hostList, DEFAULT_HOSTS);
  assert.equal(opts.cli, process.env.MULTICA_CLI_PATH || "multica");
  assert.equal(opts.json, false);
  assert.equal(opts.help, undefined);
});

test("parseArgs parses flags and the DAEMON_PARITY_HOSTS fallback", () => {
  const saved = process.env.DAEMON_PARITY_HOSTS;
  try {
    process.env.DAEMON_PARITY_HOSTS = "x, y";
    assert.deepEqual(parseArgs([]).hostList, ["x", "y"]);
    assert.deepEqual(parseArgs(["--hosts", "z"]).hostList, ["z"]);
  } finally {
    if (saved === undefined) delete process.env.DAEMON_PARITY_HOSTS;
    else process.env.DAEMON_PARITY_HOSTS = saved;
  }

  const opts = parseArgs([
    "--hosts", "a,b", "--expect-grace", "15m", "--contains", "abc1234",
    "--repo", "/repo", "--cli", "/bin/cli", "--json",
  ]);
  assert.deepEqual(opts.hostList, ["a", "b"]);
  assert.equal(opts.expectGraceNS, 900e9);
  assert.equal(opts.expectGrace, "15m");
  assert.equal(opts.contains, "abc1234");
  assert.equal(opts.repo, "/repo");
  assert.equal(opts.cli, "/bin/cli");
  assert.equal(opts.json, true);

  assert.equal(parseArgs(["--help"]).help, true);
});

test("parseArgs rejects bad input", () => {
  assert.throws(() => parseArgs(["--expect-grace", "banana"]), /--expect-grace/);
  assert.throws(() => parseArgs(["--expect-grace", ""]), /--expect-grace requires a value/);
  assert.throws(() => parseArgs(["--hosts", ""]), /--hosts requires a value/);
  assert.throws(() => parseArgs(["--hosts"]), /--hosts requires a value/);
  assert.throws(() => parseArgs(["--bogus"]), /unknown argument/);
});

// ---------------------------------------------------------------------------
// End-to-end spawns (fake CLI only; never a user-installed binary)
// ---------------------------------------------------------------------------

function writeFakeCli(root, name, source) {
  const file = join(root, name);
  writeFileSync(file, `#!/usr/bin/env node\n${source}\n`);
  chmodSync(file, 0o755);
  return file;
}

function fakeRuntimeCli(root, runtimes) {
  return writeFakeCli(root, "fake-cli.mjs", `process.stdout.write(${JSON.stringify(JSON.stringify(runtimes))});`);
}

function spawnParity(args, env = {}) {
  return spawnSync(process.execPath, [script, ...args], { encoding: "utf8", env: { ...process.env, ...env } });
}

function git(cwd, ...args) {
  const out = spawnSync("git", args, { cwd, encoding: "utf8" });
  assert.equal(out.status, 0, out.stderr);
  return out.stdout.trim();
}

test("e2e: exits 0 on parity and 1 on drift", (t) => {
  const root = makeRoot(t);
  const okCli = fakeRuntimeCli(root, [
    runtimeRow("00-ddv-server"),
    runtimeRow("00-ddv-server"),
    runtimeRow("02-xiaomi12s-server"),
    runtimeRow("03-flip5-server"),
  ]);

  const ok = spawnParity(["--cli", okCli, "--hosts", "00-ddv-server,02-xiaomi12s-server,03-flip5-server"]);
  assert.equal(ok.status, 0, ok.stderr);
  assert.match(ok.stdout, /Daemon parity OK across 3 host\(s\)/);

  const drift = spawnParity(["--cli", okCli, "--hosts", "00-ddv-server,02-xiaomi12s-server"], {});
  // Same CLI still matches; build a genuinely drifting one.
  const driftCli = writeFakeCli(root, "fake-drift.mjs", `process.stdout.write(${JSON.stringify(JSON.stringify([
    runtimeRow("00-ddv-server"),
    runtimeRow("00-ddv-server", { metadata: { cli_version: "0.17.4-abcdef12345-26DEC30-1318" } }),
    runtimeRow("02-xiaomi12s-server"),
  ]))});`);
  const bad = spawnParity(["--cli", driftCli, "--hosts", "00-ddv-server,02-xiaomi12s-server"]);
  assert.equal(bad.status, 1);
  assert.match(bad.stderr, /mixed CLI SHAs/);
  assert.equal(drift.status, 0);
});

test("e2e: exits 2 when the CLI cannot run, fails, or args are bad", (t) => {
  const root = makeRoot(t);
  const failing = writeFakeCli(root, "fake-fail.mjs", "process.stderr.write('boom'); process.exit(3);");
  const missing = spawnParity(["--cli", join(root, "no-such-cli")]);
  assert.equal(missing.status, 2);
  assert.match(missing.stderr, /cannot run CLI/);

  const failed = spawnParity(["--cli", failing]);
  assert.equal(failed.status, 2);
  assert.match(failed.stderr, /exited 3/);

  const badArgs = spawnParity(["--bogus"]);
  assert.equal(badArgs.status, 2);
  assert.match(badArgs.stderr, /unknown argument/);
  assert.match(badArgs.stderr, /Usage:/);
});

test("e2e: --json emits a parseable report", (t) => {
  const root = makeRoot(t);
  const cli = fakeRuntimeCli(root, [runtimeRow("00-ddv-server")]);
  const ok = spawnParity(["--cli", cli, "--hosts", "00-ddv-server", "--json"]);
  assert.equal(ok.status, 0, ok.stderr);
  const parsed = JSON.parse(ok.stdout);
  assert.equal(parsed.ok, true);
  assert.deepEqual(parsed.findings, []);
  assert.equal(parsed.hosts[0].host, "00-ddv-server");

  const bad = spawnParity(["--cli", cli, "--hosts", "03-flip5-server", "--json"]);
  assert.equal(bad.status, 1);
  const parsedBad = JSON.parse(bad.stdout);
  assert.equal(parsedBad.ok, false);
  assert.ok(parsedBad.findings.length >= 1);
});

test("e2e: DAEMON_PARITY_HOSTS feeds the host list; envelope payloads parse", (t) => {
  const root = makeRoot(t);
  const cli = fakeRuntimeCli(root, [runtimeRow("x-host"), runtimeRow("y-host")]);
  const viaEnv = spawnParity(["--cli", cli, "--json"], { DAEMON_PARITY_HOSTS: "x-host,y-host" });
  assert.equal(viaEnv.status, 0, viaEnv.stderr);
  assert.equal(JSON.parse(viaEnv.stdout).ok, true);

  const envelope = writeFakeCli(root, "fake-envelope.mjs", `process.stdout.write(${JSON.stringify(JSON.stringify({ runtimes: [runtimeRow("x-host")] }))});`);
  const enveloped = spawnParity(["--cli", envelope, "--hosts", "x-host"]);
  assert.equal(enveloped.status, 0, enveloped.stderr);
});

test("e2e: --contains checks deployment ancestry with a real git repo", (t) => {
  const root = makeRoot(t);
  const repo = join(root, "repo");
  git(root, "init", "-q", repo);
  git(repo, "config", "user.email", "parity@test.local");
  git(repo, "config", "user.name", "Parity Test");
  writeFileSync(join(repo, "a.txt"), "a\n");
  git(repo, "add", ".");
  git(repo, "commit", "-qm", "a");
  const shaA = git(repo, "rev-parse", "HEAD");
  writeFileSync(join(repo, "b.txt"), "b\n");
  git(repo, "add", ".");
  git(repo, "commit", "-qm", "b");
  const shaB = git(repo, "rev-parse", "HEAD");

  const cli = writeFakeCli(root, "fake-sha.mjs", `process.stdout.write(${JSON.stringify(JSON.stringify([
    runtimeRow("00-ddv-server", { metadata: { cli_version: `0.17.4-${shaB}-26DEC30-1318` } }),
  ]))});`);

  const newer = spawnParity(["--cli", cli, "--hosts", "00-ddv-server", "--contains", shaA, "--repo", repo]);
  assert.equal(newer.status, 0, newer.stderr);

  const older = spawnParity(["--cli", writeFakeCli(root, "fake-sha-old.mjs", `process.stdout.write(${JSON.stringify(JSON.stringify([
    runtimeRow("00-ddv-server", { metadata: { cli_version: `0.17.4-${shaA}-26DEC30-1318` } }),
  ]))});`), "--hosts", "00-ddv-server", "--contains", shaB, "--repo", repo]);
  assert.equal(older.status, 1);
  assert.match(older.stderr, /does not contain/);

  const plain = join(root, "plain");
  const notRepo = spawnParity(["--cli", cli, "--hosts", "00-ddv-server", "--contains", shaA, "--repo", plain]);
  assert.equal(notRepo.status, 2);
  assert.match(notRepo.stderr, /cannot verify --contains/);
  assert.ok(shaA && shaB);
});

test("e2e: --expect-grace and --help", (t) => {
  const root = makeRoot(t);
  const cli = fakeRuntimeCli(root, [runtimeRow("00-ddv-server")]);
  const match = spawnParity(["--cli", cli, "--hosts", "00-ddv-server", "--expect-grace", "15m"]);
  assert.equal(match.status, 0, match.stderr);

  const mismatch = spawnParity(["--cli", cli, "--hosts", "00-ddv-server", "--expect-grace", "20m"]);
  assert.equal(mismatch.status, 1);
  assert.match(mismatch.stderr, /expected 20m/);

  const help = spawnParity(["--help"]);
  assert.equal(help.status, 0);
  assert.match(help.stdout, /Usage:/);
});
test("a symlinked install still runs the gate instead of exiting 0", () => {
  const root = mkdtempSync(join(tmpdir(), "daemon-parity-link-"));
  try {
    const link = join(root, "daemon-parity.mjs");
    symlinkSync(resolve(import.meta.dirname, "daemon-parity.mjs"), link);
    const run = spawnSync(process.execPath, [link, "--cli", join(root, "no-such-cli")], { encoding: "utf8" });
    assert.equal(run.status, 2, run.stderr);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
