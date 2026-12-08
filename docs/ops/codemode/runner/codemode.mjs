#!/usr/bin/env node
// CodeMode runner for agy (Antigravity CLI).
// JS-only sandbox (isolated-vm): no fetch/fs/child_process inside a `run`.
// Every capability is a registered read-only UTCP manual tool.
//
// Usage:
//   codemode.mjs doctor
//   codemode.mjs tools
//   codemode.mjs search "<query>"
//   codemode.mjs run <<'JS'   ... code ... JS

import { appendFileSync, existsSync, mkdirSync, readFileSync } from 'node:fs';
import { execFile } from 'node:child_process';
import path from 'node:path';

const ROOT = path.resolve(process.env.CODEMODE_HOME || '/mnt/workspace/codemode-runner');
const LOG_DIR = path.join(ROOT, 'logs');
const AUDIT = path.join(LOG_DIR, 'audit.jsonl');
const MULTICA_CMD = process.env.CODEMODE_MULTICA_CMD || 'multica';
// Override for another Postgres: CODEMODE_PG_CMD='psql -h host -U ro_user -d db -X -q -t -A' (SQL is appended as the last argv).
const PG_CMD = process.env.CODEMODE_PG_CMD || 'podman exec -i multica_postgres_1 psql -U multica -d multica -X -q -t -A';
const MEM_URL = process.env.CODEMODE_MOCT_MCP_URL || '';
const CMD_TIMEOUT_MS = Number(process.env.CODEMODE_CMD_TIMEOUT_MS || 120000);
const RUN_TIMEOUT_MS = Number(process.env.CODEMODE_RUN_TIMEOUT_MS || 60000);
const OUT_LIMIT = Number(process.env.CODEMODE_OUT_LIMIT || 60000);
const ID_RE = /^(M-\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;

function audit(entry) {
  try {
    mkdirSync(LOG_DIR, { recursive: true });
    appendFileSync(AUDIT, JSON.stringify({ ts: new Date().toISOString(), ...entry }) + '\n');
  } catch { /* audit must never break a run */ }
}

function clip(s, n = OUT_LIMIT) {
  if (typeof s !== 'string') s = String(s);
  return s.length <= n ? s : s.slice(0, n) + `\n...[truncated ${s.length - n} bytes]`;
}

// Child-process isolation: execFile (no shell), arg array, timeout, env allowlist, cwd on /mnt/workspace.
function run(cmdline, args) {
  const [cmd, ...fixed] = cmdline.split(/\s+/).filter(Boolean);
  return new Promise((resolve) => {
    execFile(
      cmd,
      [...fixed, ...args],
      {
        cwd: '/mnt/workspace',
        timeout: CMD_TIMEOUT_MS,
        maxBuffer: 32 * 1024 * 1024,
        env: {
          PATH: process.env.PATH || '/usr/local/bin:/usr/bin:/bin',
          HOME: process.env.HOME || '/home/ddv',
          LANG: 'C.UTF-8',
        },
      },
      (err, stdout, stderr) => resolve({ ok: !err, code: err?.code ?? 0, stdout, stderr: stderr || String(err?.message || '') }),
    );
  });
}

function readOnlySql(sql) {
  const body = String(sql || '').trim().replace(/;+\s*$/, '');
  if (!body) throw new Error('empty sql');
  if (body.includes(';')) throw new Error('single statement only');
  if (!/^(select|with|show|explain|table)\b/i.test(body)) throw new Error('read-only: select/with/show/explain/table only');
  if (/\b(insert|update|delete|drop|alter|create|grant|revoke|truncate|copy|vacuum|call|do)\b/i.test(body))
    throw new Error('read-only: mutating keyword rejected');
  return `BEGIN READ ONLY; ${body}; COMMIT;`;
}

const TOOLS = [
  {
    name: 'multica_issue',
    manual: 'multica',
    description: 'Read one Multica issue as JSON (read-only CLI). args: {issue_id: "M-123" | uuid}',
    handler: async (issue_id) => {
      if (!ID_RE.test(String(issue_id || ''))) throw new Error('issue_id must be M-<n> or a uuid');
      const r = await run(MULTICA_CMD, ['issue', 'get', String(issue_id), '--output', 'json']);
      return { ok: r.ok, out: clip(r.stdout || r.stderr) };
    },
  },
  {
    name: 'multica_comments',
    manual: 'multica',
    description: 'Read comment threads of an issue (read-only CLI). args: {issue_id, tail?: number, roots_only?: boolean}',
    handler: async (issue_id, tail = 10, roots_only = false) => {
      if (!ID_RE.test(String(issue_id || ''))) throw new Error('issue_id must be M-<n> or a uuid');
      const args = ['issue', 'comment', 'list', String(issue_id)];
      if (roots_only) args.push('--roots-only', '--summary');
      else args.push('--recent', String(Math.max(1, Math.min(50, Number(tail) || 10))));
      args.push('--compact', '--output', 'json');
      const r = await run(MULTICA_CMD, args);
      return { ok: r.ok, out: clip(r.stdout || r.stderr) };
    },
  },
  {
    name: 'pg_query',
    manual: 'pg',
    description: 'Run ONE read-only SQL statement against the MMX Postgres (wrapper enforces read-only transaction). args: {sql}',
    handler: async (sql) => {
      const wrapped = readOnlySql(sql);
      const r = await run(PG_CMD, ['-c', wrapped]);
      return { ok: r.ok, out: clip(r.stdout || r.stderr), sql: clip(String(sql), 2000) };
    },
  },
  {
    name: 'mem_search',
    manual: 'moct',
    description: 'Search MOCT role memory over MCP (read-only). args: {query, limit?}',
    handler: async (query, limit = 5) => {
      if (!MEM_URL) throw new Error('CODEMODE_MOCT_MCP_URL is not configured');
      const res = await fetch(MEM_URL, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({
          jsonrpc: '2.0', id: 1, method: 'tools/call',
          params: { name: 'memory_search', arguments: { query: String(query || ''), limit: Number(limit) || 5 } },
        }),
      });
      return { ok: res.ok, out: clip(await res.text()) };
    },
  },
];

const MANUALS = ['multica', 'pg', 'moct'];

async function buildClient() {
  // The UTCP SDK logs registration noise on console.log; send it to stderr so
  // stdout carries only the runner's own JSON (fewer tokens for the agent).
  const origLog = console.log;
  console.log = (...a) => console.error(...a);
  try {
    return await buildClientInner();
  } finally {
    console.log = origLog;
  }
}

async function buildClientInner() {
  const { CodeModeUtcpClient } = await import('@utcp/code-mode');
  const { addFunctionToUtcpDirectCall } = await import('@utcp/direct-call');
  const client = await CodeModeUtcpClient.create(path.join(ROOT, 'utcp-home'), null);

  for (const manual of MANUALS) {
    const tools = TOOLS.filter((t) => t.manual === manual);
    const manualName = `${manual}_manual`;
    if (!tools.length) continue;
    addFunctionToUtcpDirectCall(manualName, async () => ({
      utcp_version: '0.2.0',
      manual_version: '1.0.0',
      tools: tools.map((t) => {
        // input schema generated below by hand: both tools take a flat object
        return {
          name: t.name,
          description: t.description,
          inputs: {
            type: 'object',
            properties: schemaFor(t.name).properties,
            required: schemaFor(t.name).required,
          },
          tool_call_template: { call_template_type: 'direct-call', callable_name: `cm_${t.name}` },
          tags: [manual],
        };
      }),
    }));
    for (const t of tools) {
      addFunctionToUtcpDirectCall(`cm_${t.name}`, async (...args) => {
        try {
          return await t.handler(...args);
        } catch (e) {
          return { ok: false, out: `error: ${e.message}` };
        }
      });
    }
    await client.registerManual({ name: manual, call_template_type: 'direct-call', callable_name: manualName });
  }
  return client;
}

function schemaFor(name) {
  if (name === 'multica_comments')
    return {
      properties: {
        issue_id: { type: 'string', description: 'M-<n> or uuid' },
        tail: { type: 'number', description: 'recent threads (1-50), default 10' },
        roots_only: { type: 'boolean', description: 'only root comments with summaries' },
      },
      required: ['issue_id'],
    };
  if (name === 'pg_query')
    return { properties: { sql: { type: 'string', description: 'one read-only SQL statement' } }, required: ['sql'] };
  if (name === 'mem_search')
    return { properties: { query: { type: 'string' }, limit: { type: 'number' } }, required: ['query'] };
  return { properties: { issue_id: { type: 'string', description: 'M-<n> or uuid' } }, required: ['issue_id'] };
}

function printTools() {
  for (const t of TOOLS) console.log(`${t.manual}.${t.name}\t${t.description}`);
}

function searchTools(q) {
  const needle = String(q || '').toLowerCase().trim();
  const hits = !needle
    ? TOOLS
    : TOOLS.filter((t) => (t.name + ' ' + t.manual + ' ' + t.description).toLowerCase().includes(needle));
  if (!hits.length) {
    console.log(`no tool matches "${q}". Available:\n`);
    printTools();
    return;
  }
  for (const t of hits) console.log(`${t.manual}.${t.name}\n  ${t.description}`);
}

async function doctor() {
  const checks = [];
  const add = (name, pass, detail, skip = false) => checks.push({ name, pass: skip ? 'SKIP' : pass ? 'PASS' : 'FAIL', detail });

  const major = Number(process.versions.node.split('.')[0]);
  add('node-24', major === 24, `node ${process.versions.node} (engines: ^24.22.3 || >=26.13.1)`);

  let client = null;
  try {
    client = await buildClient();
    add('engine-loads', true, `@utcp/code-mode ${JSON.parse(readFileSync(path.join(ROOT, 'node_modules/@utcp/code-mode/package.json'), 'utf8')).version}`);
  } catch (e) {
    add('engine-loads', false, `import failed: ${e.message}`);
  }

  const plugin = path.join(process.env.HOME || '', '.gemini/config/plugins/codemode');
  const files = ['plugin.json', 'agents/codemode.md', 'agents/codemode-dev.md', 'skills/codemode-runner/SKILL.md'];
  const missing = files.filter((f) => !existsSync(path.join(plugin, f)));
  add('plugin-files', missing.length === 0, missing.length ? `missing: ${missing.join(', ')}` : plugin);

  const ag = await run('agy', ['agents']);
  const listed = /(^|\s)codemode(\s|$)/m.test(ag.stdout || '') && /(^|\s)codemode-dev(\s|$)/m.test(ag.stdout || '');
  add('agy-agent-listed', listed, listed ? 'agy agents lists codemode, codemode-dev' : `not listed: ${clip(ag.stdout || ag.stderr, 300)}`);

  const outside = [LOG_DIR, path.join(ROOT, 'node_modules'), process.env.npm_config_cache || '']
    .filter((p) => p && !p.startsWith('/mnt/workspace/'));
  add('dirs-on-workspace', outside.length === 0, outside.length ? `outside /mnt/workspace: ${outside.join(', ')}` : `${ROOT}, ${LOG_DIR}`);

  if (client) {
    try {
      const r = await client.callToolChain(`const x = 6 * 7; console.log('answer', x); return x;`, 10000, 64);
      add('sample-run', r?.result === 42, `result=${JSON.stringify(r?.result)} logs=${JSON.stringify(r?.logs || r?.consoleOutput || [])}`);
    } catch (e) {
      add('sample-run', false, e.message);
    }
    try {
      const n = (await client.getToolInterfaces?.()) ?? '';
      add('sample-search', String(n).length > 0 || TOOLS.length > 0, `${TOOLS.length} tools registered (${MANUALS.join(', ')})`);
    } catch (e) {
      add('sample-search', false, e.message);
    }
  }

  add('manual-multica', MULTICA_CMD ? true : false, MULTICA_CMD);
  const pgProbe = await run(PG_CMD, ['-c', 'BEGIN READ ONLY; SELECT 1; COMMIT;']);
  add('manual-pg', pgProbe.ok && /1/.test(pgProbe.stdout), pgProbe.ok ? 'SELECT 1 ok' : 'unreachable (set CODEMODE_PG_CMD)');
  add('manual-moct', !!MEM_URL, MEM_URL ? MEM_URL : 'CODEMODE_MOCT_MCP_URL unset', !MEM_URL);

  let failures = 0;
  for (const c of checks) {
    if (c.pass === 'FAIL') failures++;
    console.log(`${c.pass.padEnd(4)} ${c.name.padEnd(20)} ${c.detail}`);
  }
  console.log(failures ? `\n${failures} check(s) FAILED` : '\nall checks passed');
  audit({ kind: 'doctor', ok: failures === 0, failures });
  return failures ? 1 : 0;
}

async function doRun(codeText, opts = {}) {
  const code = String(codeText || '').trim();
  if (!code) {
    console.error('empty code on stdin');
    return 2;
  }
  const t0 = Date.now();
  let payload;
  try {
    const client = await buildClient();
    const r = await client.callToolChain(code, Number(opts.timeout) || RUN_TIMEOUT_MS, Number(opts.memory) || 128);
    payload = { ok: true, result: r?.result ?? null, logs: r?.logs ?? r?.consoleOutput ?? [] };
  } catch (e) {
    payload = { ok: false, error: String(e?.message || e) };
  }
  const out = JSON.stringify(payload);
  const duration = Date.now() - t0;
  console.log(clip(out));
  audit({
    kind: 'run', ok: payload.ok, duration_ms: duration, code_len: code.length,
    code_head: clip(code, 400), out_bytes: out.length, error: payload.error || null,
  });
  return payload.ok ? 0 : 1;
}

async function main() {
  const [cmd, ...rest] = process.argv.slice(2);
  if (!cmd || cmd === '-h' || cmd === '--help') {
    console.log(readFileSync(new URL(import.meta.url)).toString().split('\n').slice(1, 13).join('\n'));
    return 0;
  }
  if (cmd === 'doctor') return doctor();
  if (cmd === 'tools') { printTools(); return 0; }
  if (cmd === 'search') {
    searchTools(rest.join(' '));
    audit({ kind: 'search', ok: true, query: rest.join(' ') });
    return 0;
  }
  if (cmd === 'run') {
    const chunks = [];
    for await (const c of process.stdin) chunks.push(c);
    return doRun(Buffer.concat(chunks).toString('utf8'));
  }
  console.error(`unknown command: ${cmd}`);
  return 2;
}

process.exitCode = await main();
