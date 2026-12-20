#!/usr/bin/env node
// Path filtering and aggregate gates share this fail-closed decision contract.
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

export const filters = JSON.parse(
  readFileSync(new URL("../.github/ci-paths.json", import.meta.url), "utf8"),
);

export function decideScopes(event, filtered) {
  const full = event === "schedule" || event === "workflow_dispatch";
  if (!full && event !== "push" && event !== "pull_request") {
    throw new Error(`Unsupported CI event: ${event}`);
  }
  const outputs = { full: String(full) };
  for (const scope of Object.keys(filters)) {
    if (!full && filtered[scope] !== "true" && filtered[scope] !== "false") {
      throw new Error(`Missing or invalid path-filter result: ${scope}`);
    }
    outputs[scope] = full ? "true" : filtered[scope];
  }
  // A push to main/multica-moct is a merged SHA that M-151 deploys from, and
  // deploy downloads the CI artifacts instead of rebuilding (M-161). Every
  // merge must therefore produce BOTH product artifacts, whatever the paths
  // were — a backend-only merge still publishes web-dist.
  if (event === "push") {
    outputs.frontend = "true";
    outputs.backend = "true";
  }
  // Product builds already install dependencies and run the shared checks.
  // Only allocate a separate runner when quality is the sole frontend work.
  outputs.quality_only = String(outputs.quality === "true" && outputs.frontend === "false");
  return outputs;
}

// Self-hosted runner gate (M-150): fail-closed, and the fork guard is evaluated
// before any repo variable is consulted — vars are readable from fork PRs.
export function decideRunner({ event, headRepo, repository, actor, allowlist, ciRunner, depsChanged, reviewDecision }) {
  if (event !== "pull_request" && event !== "push") {
    return { runner: '["ubuntu-latest"]', self_hosted: "false", unreviewed_deps: "false", container_capable: "false" };
  }
  // push events only fire in this repository; PRs must come from it too.
  if (event === "pull_request" && headRepo !== repository) {
    return { runner: '["ubuntu-latest"]', self_hosted: "false", unreviewed_deps: "false", container_capable: "false" };
  }
  let actors = [];
  if (allowlist) {
    try {
      const parsed = JSON.parse(allowlist);
      actors = Array.isArray(parsed) ? parsed.map(String) : [];
    } catch {
      actors = allowlist.split(",").map((name) => name.trim()).filter(Boolean);
    }
  }
  let labels = null;
  if (ciRunner) {
    try {
      const parsed = JSON.parse(ciRunner);
      labels = Array.isArray(parsed) && parsed.length > 0 ? parsed.map(String) : null;
    } catch {
      // Malformed CI_RUNNER fails closed to hosted: a bad runs-on label list
      // would queue jobs on runners that never pick them up.
      labels = null;
    }
  }
  const eligible = labels !== null && actors.includes(actor);
  const runner = eligible ? JSON.stringify(labels) : '["ubuntu-latest"]';
  const unreviewedDeps =
    eligible && event === "pull_request" && depsChanged === "true" && reviewDecision !== "APPROVED";
  // Container-capable runners are the ddv-server rootless-podman pool (mmx
  // label). Phone (ARM64) runners cannot run containers, so mmx-firewall
  // (container isolation proof) must not be required there.
  const containerCapable = eligible && Array.isArray(labels) && labels.includes("mmx");
  return { runner, self_hosted: String(eligible), unreviewed_deps: String(unreviewedDeps), container_capable: String(containerCapable) };
}

export function checkGate(needs, jobScopes) {
  if (needs.changes?.result !== "success") {
    throw new Error("Path filtering did not succeed");
  }
  for (const [job, scope] of Object.entries(jobScopes)) {
    const selected = needs.changes.outputs?.[scope];
    if (selected !== "true" && selected !== "false") {
      throw new Error(`Missing or invalid scope: ${scope}`);
    }
    const expected = selected === "true" ? "success" : "skipped";
    if (needs[job]?.result !== expected) {
      throw new Error(`${job}: expected ${expected}, got ${needs[job]?.result ?? "missing"}`);
    }
  }
  // A newly added dependency must have a declared scope before the gate can pass.
  for (const job of Object.keys(needs)) {
    if (job !== "changes" && !Object.hasOwn(jobScopes, job)) {
      throw new Error(`Unchecked dependency: ${job}`);
    }
  }
}

// Top-level gate for the `ci` check (M-324): it aggregates the product
// aggregates and the self-hosted firewall. The aggregates always run — their
// `if: !cancelled()` does not gate on paths — and report `success` even when
// every sub-job skipped, so they are gated on result alone. Only the jobs in
// `conditionalJobs` are path-conditional through a `changes` output.
export function checkTopLevelGate(needs, conditionalJobs) {
  if (needs.changes?.result !== "success") {
    throw new Error("Path filtering did not succeed");
  }
  for (const [job, scope] of Object.entries(conditionalJobs)) {
    const selected = needs.changes.outputs?.[scope];
    if (selected !== "true" && selected !== "false") {
      throw new Error(`Missing or invalid scope: ${scope}`);
    }
    const expected = selected === "true" ? "success" : "skipped";
    if (needs[job]?.result !== expected) {
      throw new Error(`${job}: expected ${expected}, got ${needs[job]?.result ?? "missing"}`);
    }
  }
  for (const [job, value] of Object.entries(needs)) {
    if (job === "changes" || Object.hasOwn(conditionalJobs, job)) continue;
    if (value?.result !== "success") {
      throw new Error(`${job}: expected success, got ${value?.result ?? "missing"}`);
    }
  }
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  try {
    switch (process.argv[2]) {
      case "decide": {
        const outputs = decideScopes(process.env.EVENT_NAME, JSON.parse(process.env.FILTER_RESULTS));
        appendFileSync(process.env.GITHUB_OUTPUT,
          Object.entries(outputs).map(([key, value]) => `${key}=${value}\n`).join(""));
        break;
      }
      case "runner": {
        const result = decideRunner({
          event: process.env.EVENT_NAME,
          headRepo: process.env.HEAD_REPO || "",
          repository: process.env.REPOSITORY || "",
          actor: process.env.ACTOR || "",
          allowlist: process.env.ALLOWLIST,
          ciRunner: process.env.CI_RUNNER,
          depsChanged: process.env.DEPS_CHANGED,
          reviewDecision: process.env.REVIEW_DECISION || "",
        });
        appendFileSync(process.env.GITHUB_OUTPUT,
          Object.entries(result).map(([key, value]) => `${key}=${value}\n`).join(""));
        console.error(`runner gate: event=${process.env.EVENT_NAME} actor=${process.env.ACTOR} -> ${result.runner} (self_hosted=${result.self_hosted}, unreviewed_deps=${result.unreviewed_deps})`);
        break;
      }
      case "gate":
        checkGate(JSON.parse(process.env.NEEDS_JSON), JSON.parse(process.env.JOB_SCOPES));
        console.log("All selected CI jobs succeeded; only unselected jobs were skipped.");
        break;
      case "gate-ci":
        checkTopLevelGate(JSON.parse(process.env.NEEDS_JSON), JSON.parse(process.env.CONDITIONAL_JOBS || "{}"));
        console.log("All aggregate CI jobs succeeded; only path-skipped jobs were skipped.");
        break;
      default:
        throw new Error("Usage: node scripts/ci-scope.mjs decide|runner|gate|gate-ci");
    }
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
