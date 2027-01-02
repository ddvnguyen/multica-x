#!/usr/bin/env node
// Aggregate one tag's runs + rubric into a raw weighted score, and compute
// paired A/B lift metrics (pass-rate lift, harm-rate, tool-call delta) when
// control and treatment arms are both present.
// Usage:
//   node compute.mjs --tag <tag> [--json]
//   node compute.mjs --control <tagA> --treatment <tagB> [--json]
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
export const WEIGHT = {
  G1: 7.5, G2: 7.5, G3: 7.5, G4: 7.5,
  R1: 6.25, R2: 6.25, R3: 6.25, R4: 6.25,
  V1: 5, V2: 5, V3: 5, V4: 5,
  P1: 6.25, P2: 6.25, P3: 6.25, P4: 6.25,
  H1: 7.5, H2: 7.5, H3: 5, H4: 5,
};
const HELDOUT = (t) => t[0] === 'H';
const RUBRIC_GRADED = (t) => /^([VP]\d|H[34]$)/.test(t);
const CAT = (t) => (
  t[0] === 'G' ? 'go' :
  t[0] === 'R' ? 'react' :
  t[0] === 'V' ? 'review' :
  t[0] === 'P' ? 'plan' : 'heldout'
);
const round = (n, digits = 2) => {
  const f = 10 ** digits;
  return Math.round(n * f) / f;
};
const mean = (arr) => (arr.length ? arr.reduce((a, b) => a + b, 0) / arr.length : 0);

function lookupRubric(rubric, rec) {
  if (!rubric) return null;
  const attempt = rec.attempt || 1;
  if (rec.arm && rubric[`${rec.task}:${rec.arm}:${attempt}`]) return rubric[`${rec.task}:${rec.arm}:${attempt}`];
  if (rubric[`${rec.task}:${attempt}`]) return rubric[`${rec.task}:${attempt}`];
  if (rubric[rec.task]) return rubric[rec.task];
  return null;
}

export function aggregateRecords(recs, rubric = {}, tag = 'eval') {
  const rows = recs.map((r) => {
    const rb = lookupRubric(rubric, r);
    const score = rb && typeof rb.score === 'number' ? rb.score : r.pass ? 1 : 0;
    return {
      ...r,
      attempt: r.attempt || 1,
      score,
      ungraded: RUBRIC_GRADED(r.task) && typeof rb?.score !== 'number',
      graded_by: rb ? (rb.grader || 'rubric') : 'executable check',
    };
  });

  // Group by task so repeat runs average instead of inflating totals.
  const byTask = new Map();
  for (const row of rows) {
    if (!byTask.has(row.task)) byTask.set(row.task, []);
    byTask.get(row.task).push(row);
  }

  const perTask = [];
  const byCat = {};
  let raw = 0;
  let v1Tasks = 0;
  let heldoutRaw = 0;
  let heldoutWeight = 0;
  let totalTokens = 0;
  let totalCost = 0;
  let totalToolCalls = 0;

  for (const [task, taskRows] of byTask.entries()) {
    const meanScore = mean(taskRows.map((r) => r.score ?? 0));
    const meanTokens = mean(taskRows.map((r) => r.total_tokens || 0));
    const meanMs = mean(taskRows.map((r) => r.duration_ms || 0));
    const meanTools = mean(taskRows.map((r) => r.tool_calls || 0));
    const w = WEIGHT[task] || 0;
    // Held-out tasks score separately so raw_score stays on the v1 0-100 scale.
    if (HELDOUT(task)) {
      heldoutRaw += w * meanScore;
      heldoutWeight += w;
    } else {
      raw += w * meanScore;
      v1Tasks += 1;
    }

    const cat = CAT(task);
    byCat[cat] = byCat[cat] || { n: 0, weigh: 0, score: 0 };
    byCat[cat].n += 1;
    byCat[cat].weigh += w * meanScore;
    byCat[cat].score += meanScore;

    for (const r of taskRows) {
      totalTokens += r.total_tokens || 0;
      totalCost += r.cost_usd || 0;
      totalToolCalls += r.tool_calls || 0;
    }

    perTask.push({
      task,
      score: round(meanScore, 4),
      attempts: taskRows.length,
      attempt_scores: taskRows.map((r) => r.score),
      graded_by: taskRows[0].graded_by,
      ungraded: taskRows.some((r) => r.ungraded),
      tokens: Math.round(meanTokens),
      tool_calls: round(meanTools, 2),
      ms: Math.round(meanMs),
      error: taskRows.find((r) => r.error)?.error ? String(taskRows.find((r) => r.error).error).slice(0, 120) : null,
    });
  }

  const maxAttempts = perTask.reduce((m, t) => Math.max(m, t.attempts), 0);
  return {
    tag,
    model: rows[0]?.model,
    arm: rows.every((r) => r.arm === rows[0]?.arm) ? (rows[0]?.arm || null) : 'mixed',
    tasks: perTask.length,
    runs: rows.length,
    repeat_count: maxAttempts,
    raw_score: v1Tasks ? round(raw, 2) : null,
    heldout_score: heldoutWeight ? round((heldoutRaw / heldoutWeight) * 100, 2) : null,
    by_category: Object.fromEntries(
      Object.entries(byCat).map(([k, v]) => [k, { tasks: v.n, weighted: round(v.weigh, 2), mean: round(v.score / v.n, 2) }])
    ),
    total_tokens: totalTokens,
    tokens_per_task: rows.length ? Math.round(totalTokens / rows.length) : 0,
    total_tool_calls: totalToolCalls,
    mean_tool_calls: rows.length ? round(totalToolCalls / rows.length, 2) : 0,
    cost_usd: round(totalCost, 6),
    metered: rows.some((r) => r.metered),
    unmetered_runs: rows.filter((r) => !r.metered).length,
    per_task: perTask,
  };
}

export function computeABSummary(controlAgg, treatmentAgg) {
  const controlMap = new Map(controlAgg.per_task.map((t) => [t.task, t]));
  const treatmentMap = new Map(treatmentAgg.per_task.map((t) => [t.task, t]));
  const shared = [...controlMap.keys()].filter((t) => treatmentMap.has(t)).sort();
  // A missing rubric grade is not a failure; leave the pair out instead of reporting harm or lift.
  const ungraded = shared.filter((t) => controlMap.get(t).ungraded || treatmentMap.get(t).ungraded);
  const paired = shared.filter((t) => !ungraded.includes(t));

  const improved = [];
  const harmed = [];
  const unchanged = [];
  const ctrlScores = [];
  const trtScores = [];
  const ctrlTools = [];
  const trtTools = [];
  const ctrlTokens = [];
  const trtTokens = [];

  for (const task of paired) {
    const c = controlMap.get(task);
    const t = treatmentMap.get(task);
    ctrlScores.push(c.score);
    trtScores.push(t.score);
    ctrlTools.push(c.tool_calls);
    trtTools.push(t.tool_calls);
    ctrlTokens.push(c.tokens);
    trtTokens.push(t.tokens);
    if (t.score > c.score) improved.push(task);
    else if (t.score < c.score) harmed.push(task);
    else unchanged.push(task);
  }

  const ctrlPassRate = mean(ctrlScores);
  const trtPassRate = mean(trtScores);
  const ctrlToolMean = mean(ctrlTools);
  const trtToolMean = mean(trtTools);
  const toolDelta = trtToolMean - ctrlToolMean;
  const ctrlCostMean = controlAgg.runs ? controlAgg.cost_usd / controlAgg.runs : 0;
  const trtCostMean = treatmentAgg.runs ? treatmentAgg.cost_usd / treatmentAgg.runs : 0;

  return {
    paired_tasks: paired.length,
    ungraded_tasks: ungraded,
    control_pass_rate: round(ctrlPassRate, 4),
    treatment_pass_rate: round(trtPassRate, 4),
    pass_rate_lift: round(trtPassRate - ctrlPassRate, 4),
    harm_rate: paired.length ? round(harmed.length / paired.length, 4) : 0,
    win_rate: paired.length ? round(improved.length / paired.length, 4) : 0,
    improved_tasks: improved,
    harmed_tasks: harmed,
    unchanged_tasks: unchanged,
    control_mean_tool_calls: round(ctrlToolMean, 2),
    treatment_mean_tool_calls: round(trtToolMean, 2),
    tool_call_delta: round(toolDelta, 2),
    tool_call_delta_pct: ctrlToolMean > 0 ? round((toolDelta / ctrlToolMean) * 100, 1) : null,
    token_delta: Math.round(mean(trtTokens) - mean(ctrlTokens)),
    cost_delta_usd: round(trtCostMean - ctrlCostMean, 6),
  };
}

function loadTag(tag) {
  const recs = fs.readFileSync(path.join(here, 'results', `${tag}.jsonl`), 'utf8')
    .trim().split('\n').filter(Boolean).map((l) => JSON.parse(l));
  const rubricFile = path.join(here, 'results', `${tag}.rubric.json`);
  const rubric = fs.existsSync(rubricFile) ? JSON.parse(fs.readFileSync(rubricFile, 'utf8')) : {};
  return { recs, rubric };
}

function printSummary(out) {
  console.log(`${out.tag} (${out.model}): raw=${out.raw_score} heldout=${out.heldout_score} tasks=${out.tasks} runs=${out.runs} tools/run=${out.mean_tool_calls} tokens/task=${out.tokens_per_task} cost=$${out.cost_usd}`);
  for (const [k, v] of Object.entries(out.by_category)) {
    console.log(`  ${k}: mean=${v.mean} weighted=${v.weighted}`);
  }
  for (const t of out.per_task) {
    const rep = t.attempts > 1 ? ` (x${t.attempts})` : '';
    console.log(`  ${t.task}${rep} ${t.score} tools=${t.tool_calls} ${t.tokens}tok ${Math.round(t.ms / 1000)}s ${t.error ? 'ERR' : ''}`);
  }
  if (out.ab_summary) {
    const ab = out.ab_summary;
    console.log(`  A/B paired (${ab.paired_tasks} tasks): lift=${ab.pass_rate_lift >= 0 ? '+' : ''}${ab.pass_rate_lift} (${ab.control_pass_rate} -> ${ab.treatment_pass_rate}) harm_rate=${ab.harm_rate} win_rate=${ab.win_rate} tool_delta=${ab.tool_call_delta >= 0 ? '+' : ''}${ab.tool_call_delta}`);
  }
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const args = process.argv.slice(2);
  const arg = (n, d) => { const i = args.indexOf(`--${n}`); return i >= 0 ? args[i + 1] : d; };
  const jsonMode = args.includes('--json');
  const controlTag = arg('control');
  const treatmentTag = arg('treatment');

  if (controlTag && treatmentTag) {
    const c = loadTag(controlTag);
    const t = loadTag(treatmentTag);
    const control = aggregateRecords(c.recs, c.rubric, controlTag);
    const treatment = aggregateRecords(t.recs, t.rubric, treatmentTag);
    const ab_summary = computeABSummary(control, treatment);
    if (jsonMode) console.log(JSON.stringify({ control, treatment, ab_summary }, null, 2));
    else {
      printSummary(control);
      printSummary(treatment);
      console.log(`A/B paired (${ab_summary.paired_tasks} tasks): lift=${ab_summary.pass_rate_lift >= 0 ? '+' : ''}${ab_summary.pass_rate_lift} (${ab_summary.control_pass_rate} -> ${ab_summary.treatment_pass_rate}) harm_rate=${ab_summary.harm_rate} win_rate=${ab_summary.win_rate} tool_delta=${ab_summary.tool_call_delta >= 0 ? '+' : ''}${ab_summary.tool_call_delta}`);
    }
    process.exit(0);
  }

  const tag = arg('tag');
  if (!tag) {
    console.error('need --tag <tag> or --control <tagA> --treatment <tagB>');
    process.exit(2);
  }
  const { recs, rubric } = loadTag(tag);
  const controlRecs = recs.filter((r) => r.arm === 'control');
  const treatmentRecs = recs.filter((r) => r.arm === 'treatment');
  let out;
  if (controlRecs.length && treatmentRecs.length) {
    const control = aggregateRecords(controlRecs, rubric, `${tag}:control`);
    const treatment = aggregateRecords(treatmentRecs, rubric, `${tag}:treatment`);
    out = { ...treatment, tag, arm: 'paired', control, treatment, ab_summary: computeABSummary(control, treatment) };
  } else {
    out = aggregateRecords(recs, rubric, tag);
  }

  if (jsonMode) console.log(JSON.stringify(out, null, 2));
  else printSummary(out);
}
