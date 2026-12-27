import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { decideLightRunner } from "./ci-scope-light.mjs";

const base = {
  event: "pull_request",
  headRepo: "ddvnguyen/multica-x",
  repository: "ddvnguyen/multica-x",
  actor: "ddvnguyen",
  allowlist: "ddvnguyen",
  ciRunner: '["self-hosted", "linux", "mmx"]',
  depsChanged: "false",
  reviewDecision: "",
};

test("light routing keeps the main runner when CI_RUNNER_LIGHT is unset", () => {
  for (const ciRunnerLight of [undefined, "", "   "]) {
    const result = decideLightRunner({ ...base, ciRunnerLight });
    assert.equal(result.light_runner, '["self-hosted","linux","mmx"]');
    assert.equal(result.light_self_hosted, "true");
  }
});

test("light routing selects mmx-light when CI_RUNNER is unset", () => {
  const result = decideLightRunner({ ...base, ciRunner: undefined, ciRunnerLight: '["self-hosted", "linux", "mmx-light"]' });
  assert.equal(result.light_runner, '["self-hosted","linux","mmx-light"]');
  assert.equal(result.light_self_hosted, "true");
});

test("light routing selects the non-container mmx-light pool", () => {
  const result = decideLightRunner({ ...base, ciRunnerLight: '["self-hosted", "linux", "mmx-light"]' });
  assert.equal(result.light_runner, '["self-hosted","linux","mmx-light"]');
  assert.equal(result.light_self_hosted, "true");
});

test("light routing never accepts the container-capable mmx label", () => {
  const result = decideLightRunner({ ...base, ciRunnerLight: '["self-hosted", "linux", "mmx"]' });
  assert.equal(result.light_runner, '["ubuntu-latest"]');
  assert.equal(result.light_self_hosted, "false");
});

test("light routing fails closed to hosted on malformed or empty labels", () => {
  for (const ciRunnerLight of ["not-json", "[]", "{}", '"mmx-light"']) {
    const result = decideLightRunner({ ...base, ciRunnerLight });
    assert.equal(result.light_runner, '["ubuntu-latest"]');
    assert.equal(result.light_self_hosted, "false");
  }
});

test("light routing keeps the fork guard and allowlist gates", () => {
  for (const override of [
    { actor: "unauthorized" },
    { headRepo: "other/repo" },
    { event: "workflow_dispatch" },
  ]) {
    const result = decideLightRunner({ ...base, ciRunnerLight: '["self-hosted", "linux", "mmx-light"]', ...override });
    assert.equal(result.light_runner, '["ubuntu-latest"]');
    assert.equal(result.light_self_hosted, "false");
  }
});

test("the CLI writes light outputs and exits zero", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "ci-scope-light-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const output = join(dir, "output");
  const script = fileURLToPath(new URL("./ci-scope-light.mjs", import.meta.url));
  const run = spawnSync(process.execPath, [script], {
    env: {
      ...process.env,
      GITHUB_OUTPUT: output,
      EVENT_NAME: "pull_request",
      HEAD_REPO: "ddvnguyen/multica-x",
      REPOSITORY: "ddvnguyen/multica-x",
      ACTOR: "ddvnguyen",
      ALLOWLIST: "ddvnguyen",
      CI_RUNNER: '["self-hosted", "linux", "mmx"]',
      CI_RUNNER_LIGHT: '["self-hosted", "linux", "mmx-light"]',
      DEPS_CHANGED: "false",
      REVIEW_DECISION: "",
    },
    encoding: "utf8",
  });
  assert.equal(run.status, 0, run.stderr);
  const written = readFileSync(output, "utf8");
  assert.match(written, /^light_runner=\["self-hosted","linux","mmx-light"\]$/m);
  assert.match(written, /^light_self_hosted=true$/m);
});

const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
const jobSource = workflow.slice(workflow.indexOf("\njobs:\n") + "\njobs:\n".length);
const headings = [...jobSource.matchAll(/^  ([\w-]+):$/gm)];
const jobs = Object.fromEntries(headings.map((match, index) => [
  match[1], jobSource.slice(match.index, headings[index + 1]?.index),
]));
const lightJobs = ["frontend-lint", "vscode-extension"];

test("changes job emits light runner outputs from the runner step", () => {
  assert.match(jobs.changes, /^      light_runner: \$\{\{ steps\.runner\.outputs\.light_runner \}\}$/m);
  assert.match(jobs.changes, /^      light_self_hosted: \$\{\{ steps\.runner\.outputs\.light_self_hosted \}\}$/m);
  assert.match(jobs.changes, /^          CI_RUNNER_LIGHT: \$\{\{ vars\.CI_RUNNER_LIGHT \}\}$/m);
  assert.match(jobs.changes, /^        run: node scripts\/ci-scope\.mjs runner && node scripts\/ci-scope-light\.mjs$/m);
  assert.match(jobs.changes, /scripts\/ci-scope-light\.test\.mjs/);
});

test("lint and unit jobs use the light runner and light cache flags", () => {
  for (const job of lightJobs) {
    assert.match(jobs[job], /^    runs-on: \$\{\{ fromJSON\(needs\.changes\.outputs\.light_runner\) \}\}$/m, job);
    assert.doesNotMatch(jobs[job], /outputs\.runner\b/, job);
    assert.doesNotMatch(jobs[job], /outputs\.self_hosted\b/, job);
    assert.match(jobs[job], /^          cache: \$\{\{ needs\.changes\.outputs\.light_self_hosted != 'true' && 'pnpm' \|\| '' \}\}$/m, job);
    assert.match(jobs[job], /^          SELF_HOSTED: \$\{\{ needs\.changes\.outputs\.light_self_hosted \}\}$/m, job);
    if (jobs[job].includes("Restore turbo cache")) {
      assert.match(jobs[job], /^        if: needs\.changes\.outputs\.light_self_hosted != 'true'$/m, job);
    }
  }
});

test("docs job uses the light runner and script-checks uses ubuntu-latest", () => {
  assert.match(jobs["docs-test"], /^    runs-on: \$\{\{ fromJSON\(needs\.changes\.outputs\.light_runner\) \}\}$/m);
  assert.match(jobs["script-checks"], /^    runs-on: ubuntu-latest$/m);
});

test("container and build jobs stay on the main mmx runner", () => {
  assert.match(jobs["mmx-firewall"], /^    runs-on: \$\{\{ fromJSON\(needs\.changes\.outputs\.runner\) \}\}$/m);
  assert.match(jobs["mmx-firewall"], /^    if: \$\{\{ needs\.changes\.outputs\.container_capable == 'true' \}\}$/m);
  for (const job of ["frontend-build", "frontend-quality"]) {
    assert.match(jobs[job], /^    runs-on: \$\{\{ fromJSON\(needs\.changes\.outputs\.runner\) \}\}$/m, job);
    assert.doesNotMatch(jobs[job], /outputs\.light_/, job);
  }
});
