#!/usr/bin/env node
// Non-container ("light") runner routing for lint/unit jobs (M-1109).
// Kept separate from decideRunner() so the container-capable mmx pool and its
// mmx-firewall gate are unchanged; arm64 phone runners only get CI_RUNNER_LIGHT.
import { appendFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { decideRunner } from "./ci-scope.mjs";

const HOSTED = '["ubuntu-latest"]';

export function decideLightRunner({
  event,
  headRepo,
  repository,
  actor,
  allowlist,
  ciRunner,
  ciRunnerLight,
  depsChanged,
  reviewDecision,
}) {
  // When CI_RUNNER is unset, fall back to CI_RUNNER_LIGHT so the light pool is
  // still selectable (otherwise the light runner is inert on repos without x64).
  const effectiveCiRunner = String(ciRunnerLight || "").trim() ? ciRunnerLight : ciRunner;
  const base = decideRunner({ event, headRepo, repository, actor, allowlist, ciRunner: effectiveCiRunner, depsChanged, reviewDecision });
  if (base.self_hosted !== "true") {
    return { light_runner: HOSTED, light_self_hosted: "false" };
  }
  // Unset/blank CI_RUNNER_LIGHT keeps the current single-pool behavior.
  if (!ciRunnerLight || !String(ciRunnerLight).trim()) {
    return { light_runner: base.runner, light_self_hosted: base.self_hosted };
  }
  let labels = null;
  try {
    const parsed = JSON.parse(ciRunnerLight);
    if (Array.isArray(parsed) && parsed.length > 0) labels = parsed.map(String);
  } catch {
    // Malformed CI_RUNNER_LIGHT fails closed to hosted.
  }
  // A light pool must never accept the container-capable mmx label; otherwise
  // a phone runner could be picked for container jobs and skip mmx-firewall.
  if (labels && labels.includes("mmx")) labels = null;
  return labels
    ? { light_runner: JSON.stringify(labels), light_self_hosted: "true" }
    : { light_runner: HOSTED, light_self_hosted: "false" };
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  const result = decideLightRunner({
    event: process.env.EVENT_NAME,
    headRepo: process.env.HEAD_REPO || "",
    repository: process.env.REPOSITORY || "",
    actor: process.env.ACTOR || "",
    allowlist: process.env.ALLOWLIST,
    ciRunner: process.env.CI_RUNNER,
    ciRunnerLight: process.env.CI_RUNNER_LIGHT,
    depsChanged: process.env.DEPS_CHANGED,
    reviewDecision: process.env.REVIEW_DECISION || "",
  });
  appendFileSync(
    process.env.GITHUB_OUTPUT,
    Object.entries(result).map(([key, value]) => `${key}=${value}\n`).join(""),
  );
  console.error(`light runner gate: -> ${result.light_runner} (light_self_hosted=${result.light_self_hosted})`);
}
