#!/usr/bin/env node
// Run the M-424 quality eval for one model through a uniform headless harness.
// Usage:
//   node run_eval.mjs --model opencode-go/beam-free --tag beam-free \
//     [--arm control|treatment] [--context memory.md] [--suite v1|heldout|all] \
//     [--tasks G1,R1] [--repeat 1] [--timeout 300] [--dry-run]
import { spawn, spawnSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import zlib from 'node:zlib';

const here = path.dirname(fileURLToPath(import.meta.url));
export const SUITES = {
  v1: ['G1', 'G2', 'G3', 'G4', 'R1', 'R2', 'R3', 'R4', 'V1', 'V2', 'V3', 'V4', 'P1', 'P2', 'P3', 'P4'],
  heldout: ['H1', 'H2', 'H3', 'H4'],
};
SUITES.all = [...SUITES.v1, ...SUITES.heldout];

const VALID_ARMS = new Set(['control', 'treatment']);
const FILE_WRITE_TOOL_RE = /(write|edit|patch|create|save|replace)/i;

export function runKeyFor(task, attempt = 1, arm = null) {
  const parts = [task];
  if (arm) parts.push(arm);
  if (attempt > 1) parts.push(`r${attempt}`);
  return parts.join('-');
}

export function resumeKeyFor(rec) {
  return `${rec.task}:${rec.attempt || 1}:${rec.arm || 'default'}`;
}

export function resolveTasks(suite = 'v1', tasksArg = null) {
  if (tasksArg) return tasksArg.split(',').map((t) => t.trim()).filter(Boolean);
  return SUITES[suite] || SUITES.v1;
}

// Both arms run with identical isolation: the injected --context text is the only
// A/B variable, so lift and harm can be attributed to it.
export function buildOmpArgs({ model, dir, prompt }) {
  return ['-p', '--no-session', '--mode', 'json', '--auto-approve', '--no-skills', '--no-rules', '--model', model, '--cwd', dir, prompt];
}

export function archiveTranscript(stdout, tag, runKey, baseDir = here) {
  const relPath = path.join('transcripts', tag, `${runKey}.log.jsonl.gz`);
  const absPath = path.join(baseDir, relPath);
  fs.mkdirSync(path.dirname(absPath), { recursive: true });
  const buf = Buffer.from(stdout, 'utf8');
  const sha256 = crypto.createHash('sha256').update(buf).digest('hex');
  fs.writeFileSync(absPath, zlib.gzipSync(buf, { level: 9 }));
  return {
    transcript_path: relPath.split(path.sep).join('/'),
    transcript_sha256: sha256,
  };
}

export function lastAssistantText(stdout) {
  let text = '';
  for (const line of stdout.split('\n')) {
    if (!line.startsWith('{')) continue;
    let ev;
    try { ev = JSON.parse(line); } catch { continue; }
    if (ev.type === 'message_end' && ev.message && ev.message.role === 'assistant' && Array.isArray(ev.message.content)) {
      const t = ev.message.content.filter((c) => c && c.type === 'text').map((c) => c.text || '').join('\n');
      if (t.trim()) text = t;
    }
  }
  return text;
}

function isToolCallBlock(block) {
  if (!block || typeof block !== 'object') return false;
  return block.type === 'toolCall' || block.type === 'tool_use' || block.type === 'tool-call';
}

function isToolStartEvent(ev) {
  if (!ev || typeof ev !== 'object') return false;
  return (
    ev.type === 'tool_execution_start' ||
    ev.type === 'tool_start' ||
    ev.type === 'tool_use' ||
    ev.type === 'tool_call'
  );
}

export function parseLog(stdout, task, attempt, model, dir, durationMs, code, killed, arm = null) {
  const rec = {
    task,
    attempt,
    arm: arm || null,
    model,
    dir,
    duration_ms: durationMs,
    exit: code,
    killed,
    input_tokens: 0,
    output_tokens: 0,
    cache_read: 0,
    cache_write: 0,
    total_tokens: 0,
    cost_usd: 0,
    metered: false,
    api_calls: 0,
    stop_reason: null,
    error: null,
    tool_calls: 0,
    answer_chars: 0,
  };

  const seenMessages = new Set();
  const seenToolCallIds = new Set();
  const toolNames = {};
  const partReportEvents = [];
  let anonBlockToolCalls = 0;
  let anonEventToolCalls = 0;
  let toolResultCount = 0;
  let toolErrors = 0;
  let textParts = 0;
  let thinkingParts = 0;
  let fileWrites = 0;
  let abortedParts = 0;

  const recordToolName = (name) => {
    if (!name || typeof name !== 'string') return;
    toolNames[name] = (toolNames[name] || 0) + 1;
    if (FILE_WRITE_TOOL_RE.test(name)) fileWrites += 1;
  };

  const recordToolCallId = (id, name) => {
    if (id && typeof id === 'string') {
      if (!seenToolCallIds.has(id)) {
        seenToolCallIds.add(id);
        recordToolName(name);
      }
      return true;
    }
    return false;
  };

  for (const line of stdout.split('\n')) {
    if (!line.startsWith('{')) continue;
    let ev;
    try { ev = JSON.parse(line); } catch { continue; }

    if (ev.type === 'part_report') {
      const { type: _t, ...rest } = ev;
      partReportEvents.push(rest);
      continue;
    }

    if (isToolStartEvent(ev)) {
      const id = ev.toolCallId || ev.tool_call_id || ev.call_id || ev.id;
      const name = ev.toolName || ev.tool_name || ev.name || (ev.tool && ev.tool.name);
      if (!recordToolCallId(id, name)) {
        anonEventToolCalls += 1;
        recordToolName(name);
      }
      continue;
    }

    if (ev.type === 'message_end' && ev.message) {
      const m = ev.message;
      if (m.role === 'toolResult' || m.role === 'tool') {
        toolResultCount += 1;
        if (m.isError || m.error || (m.status && m.status === 'error')) toolErrors += 1;
        const id = m.toolCallId || m.tool_call_id || m.call_id;
        if (id && !seenToolCallIds.has(id)) {
          recordToolCallId(id, m.toolName || m.name);
        }
        continue;
      }

      if (m.role === 'assistant') {
        const key = `${m.timestamp}|${m.responseId || ''}`;
        const isFirst = !seenMessages.has(key);
        if (isFirst) {
          seenMessages.add(key);
          if (m.usage) {
            rec.api_calls += 1;
            rec.input_tokens += m.usage.input || 0;
            rec.output_tokens += m.usage.output || 0;
            rec.cache_read += m.usage.cacheRead || 0;
            rec.cache_write += m.usage.cacheWrite || 0;
            rec.total_tokens += m.usage.totalTokens || 0;
            if (m.usage.cost && typeof m.usage.cost.total === 'number') {
              rec.cost_usd += m.usage.cost.total;
              if (m.usage.cost.total > 0) rec.metered = true;
            }
          }
          if (Array.isArray(m.content)) {
            for (const c of m.content) {
              if (!c || typeof c !== 'object') continue;
              if (c.type === 'text') textParts += 1;
              else if (c.type === 'thinking' || c.type === 'reasoning') thinkingParts += 1;
              else if (isToolCallBlock(c)) {
                const id = c.id || c.toolCallId || c.call_id;
                const name = c.name || c.toolName;
                if (!recordToolCallId(id, name)) {
                  anonBlockToolCalls += 1;
                  recordToolName(name);
                }
              }
            }
          }
          if (Array.isArray(m.toolResults)) {
            toolResultCount += m.toolResults.length;
            for (const tr of m.toolResults) {
              if (tr && (tr.isError || tr.error)) toolErrors += 1;
            }
          }
          if (m.stopReason === 'aborted' || m.stopReason === 'error' || m.errorMessage) {
            abortedParts += 1;
          }
        }
        rec.stop_reason = m.stopReason || rec.stop_reason;
        if (m.errorMessage) rec.error = String(m.errorMessage).slice(0, 400);
      }
      continue;
    }

    if (ev.type === 'agent_end' && Array.isArray(ev.messages)) {
      for (const m of ev.messages) {
        if (m && m.role === 'assistant' && Array.isArray(m.toolResults)) {
          toolResultCount = Math.max(toolResultCount, m.toolResults.length);
        }
      }
    }
  }

  rec.tool_calls = seenToolCallIds.size > 0
    ? seenToolCallIds.size
    : Math.max(anonBlockToolCalls, anonEventToolCalls, toolResultCount);

  if (rec.input_tokens === 0 && rec.output_tokens === 0 && !rec.error) {
    rec.error = 'no usage reported';
  }
  rec.answer = lastAssistantText(stdout);
  rec.answer_chars = rec.answer.length;
  const sortedToolNames = Object.fromEntries(
    Object.keys(toolNames).sort().map((k) => [k, toolNames[k]])
  );
  rec.part_report = {
    tool_calls: rec.tool_calls,
    tool_names: sortedToolNames,
    tool_errors: toolErrors,
    text_parts: textParts,
    thinking_parts: thinkingParts,
    file_writes: fileWrites,
    aborted_parts: abortedParts,
    ...(partReportEvents.length ? { events: partReportEvents } : {}),
  };
  return rec;
}

function spawnGrading(gradeArgs) {
  const r = spawnSync(process.execPath, [path.join(here, gradeArgs[0]), gradeArgs[1], gradeArgs[2]], { encoding: 'utf8', timeout: 240000 });
  const line = (r.stdout || '').trim().split('\n').pop() || '{}';
  try {
    const d = JSON.parse(line);
    return { pass: !!d.pass, detail: d.detail };
  } catch {
    return { pass: false, detail: `grader crashed: ${(r.stdout || '') + (r.stderr || '')}`.slice(0, 500) };
  }
}

function runTask({ task, attempt, model, tag, arm, contextText, runsRoot, resultsFile, timeoutMs }) {
  const rawPrompt = fs.readFileSync(path.join(here, 'tasks', task, 'prompt.md'), 'utf8');
  const prompt = arm === 'treatment' && contextText
    ? `${contextText.trim()}\n\n---\n\n${rawPrompt}`
    : rawPrompt;
  const key = runKeyFor(task, attempt, arm);
  const dir = path.join(runsRoot, key);
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(path.join(dir, 'TASK.md'), prompt);
  const started = Date.now();
  const env = { ...process.env };
  if (arm) env.MOCT_EVAL_ARM = arm;
  const ompArgs = buildOmpArgs({ model, dir, prompt });

  return new Promise((resolve) => {
    const child = spawn('omp', ompArgs, {
      stdio: ['ignore', 'pipe', 'pipe'],
      env,
    });
    let stdout = '';
    let stderr = '';
    let killed = false;
    const timer = setTimeout(() => { killed = true; child.kill('SIGKILL'); }, timeoutMs);
    child.stdout.on('data', (d) => { stdout += d; });
    child.stderr.on('data', (d) => { stderr += d; });
    child.on('close', (code) => {
      clearTimeout(timer);
      fs.writeFileSync(path.join(dir, 'log.jsonl'), stdout);
      fs.writeFileSync(path.join(dir, 'stderr.log'), stderr);
      const rec = parseLog(stdout, task, attempt, model, dir, Date.now() - started, code, killed ? 'timeout' : null, arm);
      const archive = archiveTranscript(stdout, tag, key, here);
      rec.transcript_path = archive.transcript_path;
      rec.transcript_sha256 = archive.transcript_sha256;
      const g = spawnGrading(['grade.mjs', task, dir]);
      rec.pass = g.pass;
      rec.grade_detail = g.detail;
      fs.appendFileSync(resultsFile, JSON.stringify(rec) + '\n');
      console.error(`[${tag}] ${key} pass=${rec.pass} tools=${rec.tool_calls} in=${rec.input_tokens} out=${rec.output_tokens} ${Math.round(rec.duration_ms / 1000)}s ${rec.error ? 'ERR ' + rec.error.slice(0, 80) : ''}`);
      resolve(rec);
    });
  });
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const args = process.argv.slice(2);
  const arg = (name, def) => {
    const i = args.indexOf(`--${name}`);
    return i >= 0 ? args[i + 1] : def;
  };
  const model = arg('model');
  const tag = arg('tag');
  const arm = arg('arm', null);
  const suite = arg('suite', 'v1');
  const tasks = resolveTasks(suite, arg('tasks'));
  const timeoutMs = Number(arg('timeout', '300')) * 1000;
  const repeat = Number(arg('repeat', '1'));
  const contextPath = arg('context', null);
  const dryRun = args.includes('--dry-run');

  if (!model || !tag) {
    console.error('need --model and --tag');
    process.exit(2);
  }
  if (arm && !VALID_ARMS.has(arm)) {
    console.error(`invalid --arm "${arm}": expected control or treatment`);
    process.exit(2);
  }
  if (!Number.isInteger(repeat) || repeat < 1) {
    console.error(`invalid --repeat "${repeat}": expected positive integer`);
    process.exit(2);
  }
  if (!tasks.length) {
    console.error(`no tasks resolved for suite "${suite}"`);
    process.exit(2);
  }
  const missing = tasks.filter((t) => !fs.existsSync(path.join(here, 'tasks', t, 'prompt.md')));
  if (missing.length) {
    console.error(`missing task prompts: ${missing.join(', ')}`);
    process.exit(2);
  }
  let contextText = '';
  if (contextPath) {
    contextText = fs.readFileSync(path.resolve(contextPath), 'utf8');
  }
  if (arm === 'treatment' && !contextText.trim()) {
    console.error('--arm treatment needs a non-empty --context file');
    process.exit(2);
  }

  if (dryRun) {
    const plan = [];
    for (let attempt = 1; attempt <= repeat; attempt += 1) {
      for (const t of tasks) {
        plan.push({
          task: t,
          attempt,
          arm: arm || null,
          key: runKeyFor(t, attempt, arm),
          prompt_path: `tasks/${t}/prompt.md`,
          prompt_chars: fs.readFileSync(path.join(here, 'tasks', t, 'prompt.md'), 'utf8').length,
          transcript_path: `transcripts/${tag}/${runKeyFor(t, attempt, arm)}.log.jsonl.gz`,
          context_attached: !!(arm === 'treatment' && contextText),
        });
      }
    }
    console.log(JSON.stringify({ model, tag, arm: arm || null, suite, repeat, timeout_s: timeoutMs / 1000, count: plan.length, plan }, null, 2));
    process.exit(0);
  }

  const runsRoot = path.join(here, 'runs', tag);
  fs.mkdirSync(runsRoot, { recursive: true });
  const resultsFile = path.join(here, 'results', `${tag}.jsonl`);
  fs.mkdirSync(path.dirname(resultsFile), { recursive: true });

  (async () => {
    const done = new Set();
    if (fs.existsSync(resultsFile)) {
      for (const line of fs.readFileSync(resultsFile, 'utf8').split('\n')) {
        if (!line.trim()) continue;
        try { done.add(resumeKeyFor(JSON.parse(line))); } catch {}
      }
    }
    for (let attempt = 1; attempt <= repeat; attempt += 1) {
      for (const t of tasks) {
        const key = resumeKeyFor({ task: t, attempt, arm });
        if (done.has(key)) { console.error(`[${tag}] ${key} already recorded, skipping`); continue; }
        await runTask({ task: t, attempt, model, tag, arm, contextText, runsRoot, resultsFile, timeoutMs });
      }
    }
    console.error('done: ' + resultsFile);
  })();
}
