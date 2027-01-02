import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import zlib from 'node:zlib';

import { aggregateRecords, computeABSummary, WEIGHT } from './compute.mjs';
import { rubricKeyFor } from './grade_rubric.mjs';
import {
  archiveTranscript,
  buildOmpArgs,
  parseLog,
  resumeKeyFor,
  runKeyFor,
  SUITES,
} from './run_eval.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));

test('parseLog deduplicates tool calls across start, assistant content, and toolResult events', () => {
  const events = [
    { type: 'tool_execution_start', toolCallId: 'tc_1', toolName: 'write' },
    {
      type: 'message_end',
      message: {
        role: 'assistant',
        timestamp: 1000,
        responseId: 'r1',
        stopReason: 'toolUse',
        usage: { input: 100, output: 20, totalTokens: 120, cost: { total: 0.001 } },
        content: [
          { type: 'thinking', thinking: 'plan' },
          { type: 'toolCall', id: 'tc_1', name: 'write' },
        ],
      },
    },
    {
      type: 'message_end',
      message: { role: 'toolResult', toolCallId: 'tc_1', toolName: 'write', isError: false },
    },
    { type: 'tool_execution_start', toolCallId: 'tc_2', toolName: 'bash' },
    {
      type: 'message_end',
      message: { role: 'toolResult', toolCallId: 'tc_2', toolName: 'bash', isError: true },
    },
    {
      type: 'message_end',
      message: {
        role: 'assistant',
        timestamp: 2000,
        responseId: 'r2',
        stopReason: 'stop',
        usage: { input: 50, output: 30, totalTokens: 80, cost: { total: 0 } },
        content: [{ type: 'text', text: 'Done.' }],
      },
    },
    { type: 'part_report', stage: 'final', ok: true },
  ];
  const stdout = events.map((e) => JSON.stringify(e)).join('\n');
  const rec = parseLog(stdout, 'G1', 1, 'test-model', '/tmp/unused', 1234, 0, null, 'treatment');

  assert.equal(rec.arm, 'treatment');
  assert.equal(rec.tool_calls, 2);
  assert.equal(rec.api_calls, 2);
  assert.equal(rec.input_tokens, 150);
  assert.equal(rec.output_tokens, 50);
  assert.equal(rec.total_tokens, 200);
  assert.equal(rec.metered, true);
  assert.equal(rec.answer, 'Done.');
  assert.equal(rec.answer_chars, 5);
  assert.deepEqual(rec.part_report, {
    tool_calls: 2,
    tool_names: { bash: 1, write: 1 },
    tool_errors: 1,
    text_parts: 1,
    thinking_parts: 1,
    file_writes: 1,
    aborted_parts: 0,
    events: [{ stage: 'final', ok: true }],
  });
});

test('parseLog handles legacy tool_start and toolResults without IDs', () => {
  const stdout = [
    JSON.stringify({ type: 'tool_start', name: 'read' }),
    JSON.stringify({ type: 'tool_start', name: 'edit' }),
    JSON.stringify({
      type: 'message_end',
      message: {
        role: 'assistant',
        timestamp: 1,
        responseId: 'x',
        usage: { input: 10, output: 5, totalTokens: 15, cost: { total: 0 } },
        content: [{ type: 'text', text: 'ok' }],
      },
    }),
  ].join('\n');
  const rec = parseLog(stdout, 'R1', 1, 'm', '/x', 100, 0, null, 'control');
  assert.equal(rec.tool_calls, 2);
  assert.equal(rec.part_report.file_writes, 1);
  assert.equal(rec.metered, false);
});

test('archiveTranscript writes valid gzipped JSONL and sha256', () => {
  const scratchBase = fs.existsSync('/mnt/workspace/tmp') ? '/mnt/workspace/tmp' : here;
  const tmpRoot = fs.mkdtempSync(path.join(scratchBase, 'tqe-arch-'));
  try {
    const sample = '{"type":"message_end"}\n{"type":"done"}\n';
    const res = archiveTranscript(sample, 'smoke', 'G1-control', tmpRoot);
    assert.equal(res.transcript_path, 'transcripts/smoke/G1-control.log.jsonl.gz');
    assert.match(res.transcript_sha256, /^[0-9a-f]{64}$/);
    const gz = fs.readFileSync(path.join(tmpRoot, res.transcript_path));
    assert.equal(zlib.gunzipSync(gz).toString('utf8'), sample);
  } finally {
    fs.rmSync(tmpRoot, { recursive: true, force: true });
  }
});

test('repeat runs average per task instead of inflating totals', () => {
  const recs = [
    { task: 'G1', attempt: 1, arm: null, model: 'm', pass: true, total_tokens: 100, tool_calls: 2, duration_ms: 1000, cost_usd: 0.01, metered: true },
    { task: 'G1', attempt: 2, arm: null, model: 'm', pass: false, total_tokens: 200, tool_calls: 4, duration_ms: 2000, cost_usd: 0.02, metered: true },
  ];
  const agg = aggregateRecords(recs, {}, 'rep-test');
  assert.equal(agg.tasks, 1);
  assert.equal(agg.runs, 2);
  assert.equal(agg.repeat_count, 2);
  // G1 weight is 7.5; mean pass score = 0.5 -> weighted = 3.75 (not 7.5)
  assert.equal(agg.raw_score, 3.75);
  assert.equal(agg.by_category.go.weighted, 3.75);
  assert.equal(agg.by_category.go.mean, 0.5);
  assert.equal(agg.mean_tool_calls, 3);
});

test('rubricKeyFor and resumeKeyFor distinguish attempts and arms', () => {
  assert.equal(runKeyFor('G1', 1, 'control'), 'G1-control');
  assert.equal(runKeyFor('G1', 2, 'treatment'), 'G1-treatment-r2');
  assert.notEqual(
    resumeKeyFor({ task: 'G1', attempt: 1, arm: 'control' }),
    resumeKeyFor({ task: 'G1', attempt: 1, arm: 'treatment' })
  );
  assert.notEqual(
    rubricKeyFor({ task: 'V1', attempt: 1, arm: 'control' }),
    rubricKeyFor({ task: 'V1', attempt: 2, arm: 'control' })
  );
  assert.notEqual(
    rubricKeyFor({ task: 'V1', attempt: 1, arm: 'control' }),
    rubricKeyFor({ task: 'V1', attempt: 1, arm: 'treatment' })
  );
});

test('computeABSummary reports pass-rate lift, harm-rate, and tool-call delta', () => {
  const control = aggregateRecords([
    { task: 'G1', attempt: 1, arm: 'control', model: 'm', pass: true, total_tokens: 100, tool_calls: 4, duration_ms: 1000, cost_usd: 0.01, metered: true },
    { task: 'G2', attempt: 1, arm: 'control', model: 'm', pass: false, total_tokens: 100, tool_calls: 4, duration_ms: 1000, cost_usd: 0.01, metered: true },
    { task: 'G3', attempt: 1, arm: 'control', model: 'm', pass: true, total_tokens: 100, tool_calls: 4, duration_ms: 1000, cost_usd: 0.01, metered: true },
    { task: 'G4', attempt: 1, arm: 'control', model: 'm', pass: false, total_tokens: 100, tool_calls: 4, duration_ms: 1000, cost_usd: 0.01, metered: true },
  ], {}, 'c');
  const treatment = aggregateRecords([
    { task: 'G1', attempt: 1, arm: 'treatment', model: 'm', pass: true, total_tokens: 90, tool_calls: 3, duration_ms: 900, cost_usd: 0.009, metered: true },
    { task: 'G2', attempt: 1, arm: 'treatment', model: 'm', pass: true, total_tokens: 90, tool_calls: 3, duration_ms: 900, cost_usd: 0.009, metered: true },
    { task: 'G3', attempt: 1, arm: 'treatment', model: 'm', pass: false, total_tokens: 90, tool_calls: 3, duration_ms: 900, cost_usd: 0.009, metered: true },
    { task: 'G4', attempt: 1, arm: 'treatment', model: 'm', pass: true, total_tokens: 90, tool_calls: 3, duration_ms: 900, cost_usd: 0.009, metered: true },
  ], {}, 't');
  const ab = computeABSummary(control, treatment);
  assert.equal(ab.paired_tasks, 4);
  assert.equal(ab.control_pass_rate, 0.5);
  assert.equal(ab.treatment_pass_rate, 0.75);
  assert.equal(ab.pass_rate_lift, 0.25);
  assert.equal(ab.harm_rate, 0.25);
  assert.equal(ab.win_rate, 0.5);
  assert.deepEqual(ab.improved_tasks, ['G2', 'G4']);
  assert.deepEqual(ab.harmed_tasks, ['G3']);
  assert.deepEqual(ab.unchanged_tasks, ['G1']);
  assert.equal(ab.tool_call_delta, -1);
  assert.equal(ab.tool_call_delta_pct, -25);
});

test('buildOmpArgs isolates both arms identically', () => {
  const ctrl = buildOmpArgs({ model: 'm', dir: '/d', prompt: 'p', arm: 'control' });
  const trt = buildOmpArgs({ model: 'm', dir: '/d', prompt: 'p', arm: 'treatment' });
  assert.deepEqual(trt, ctrl);
  assert.ok(ctrl.includes('--no-skills') && ctrl.includes('--no-rules'));
});

test('held-out tasks do not inflate raw_score', () => {
  const rubric = Object.fromEntries(Object.keys(WEIGHT).map((task) => [task, { score: 1 }]));
  const agg = aggregateRecords(Object.keys(WEIGHT).map((task) => ({ task, pass: true })), rubric);
  assert.equal(agg.raw_score, 100);
  assert.equal(agg.heldout_score, 100);
});

test('ungraded rubric tasks are excluded from A/B pairs', () => {
  const control = aggregateRecords([{ task: 'V1', pass: false }], { V1: { score: 1 } });
  const treatment = aggregateRecords([{ task: 'V1', pass: false }], { V1: { score: null } });
  const ab = computeABSummary(control, treatment);
  assert.deepEqual(ab.ungraded_tasks, ['V1']);
  assert.equal(ab.paired_tasks, 0);
  assert.equal(ab.harm_rate, 0);
});

test('held-out suite prompts exist and run_eval --dry-run succeeds for both arms', () => {
  const rubrics = JSON.parse(fs.readFileSync(path.join(here, 'checks', 'rubrics.json'), 'utf8'));
  for (const t of SUITES.heldout) {
    const p = path.join(here, 'tasks', t, 'prompt.md');
    assert.ok(fs.existsSync(p), `missing held-out prompt ${t}`);
    assert.ok(fs.readFileSync(p, 'utf8').trim().length > 100, `prompt ${t} too short`);
  }
  assert.ok(rubrics.H3 && rubrics.H4, 'missing rubrics for H3/H4');

  for (const arm of ['control', 'treatment']) {
    const r = spawnSync(
      process.execPath,
      [path.join(here, 'run_eval.mjs'), '--model', 'test/m', '--tag', 'smoke', '--arm', arm, '--context', path.join(here, 'README.md'), '--suite', 'heldout', '--repeat', '2', '--dry-run'],
      { encoding: 'utf8' }
    );
    assert.equal(r.status, 0, r.stderr);
    const parsed = JSON.parse(r.stdout);
    assert.equal(parsed.arm, arm);
    assert.equal(parsed.count, 8);
    assert.equal(parsed.plan[0].transcript_path, `transcripts/smoke/H1-${arm}.log.jsonl.gz`);
  }
});

test('run_eval rejects a treatment arm without --context', () => {
  const r = spawnSync(
    process.execPath,
    [path.join(here, 'run_eval.mjs'), '--model', 'test/m', '--tag', 'smoke', '--arm', 'treatment', '--dry-run'],
    { encoding: 'utf8' }
  );
  assert.equal(r.status, 2);
  assert.match(r.stderr, /--context/);
});

test('run_eval rejects invalid --arm values', () => {
  const r = spawnSync(
    process.execPath,
    [path.join(here, 'run_eval.mjs'), '--model', 'test/m', '--tag', 'smoke', '--arm', 'bogus', '--dry-run'],
    { encoding: 'utf8' }
  );
  assert.equal(r.status, 2);
  assert.match(r.stderr, /invalid --arm/);
});
