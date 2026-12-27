#!/usr/bin/env node
// M-1167: derive the per-process MOCT credential files from the lane's
// canonical identity-token store (docs/moct-seam.md "Team credentials").
//
// Usage: node moct-token-files.mjs <source> <human-out> <agent-out>
//
// Source (0600 JSON, moct-be's MOCT_TEAM_TOKENS shape):
//   { "<raw token>": { "kind": "human" | "member",
//                      "id": "multica:user:<uuid>" | "multica:agent:<uuid>",
//                      "isOwner": true? } }
// Outputs (0600 JSON, id -> raw token):
//   human-out: { "multica:user:<uuid>": "<raw token>" }   multica-be MOCT_HUMAN_TOKENS_FILE
//   agent-out: { "multica:agent:<uuid>": "<raw token>" }  daemon MOCT_AGENT_TOKENS_FILE
//
// The env files carry only these paths; raw JSON tokens never ride a systemd
// EnvironmentFile line. A missing source writes empty maps (fail closed; the
// consumers log one warning). A malformed source exits 1 without touching the
// outputs. Invalid entries are skipped with one warning that never contains a
// token or an actor id.
import { chmodSync, existsSync, mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

const MIN_TOKEN_LENGTH = 32;
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const [source, humanOut, agentOut] = process.argv.slice(2);
if (!source || !humanOut || !agentOut) {
  process.stderr.write("usage: moct-token-files.mjs <source> <human-out> <agent-out>\n");
  process.exit(2);
}

function writeJson0600(path, value) {
  mkdirSync(dirname(path), { recursive: true });
  const tmp = `${path}.tmp.${process.pid}`;
  try {
    writeFileSync(tmp, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
    chmodSync(tmp, 0o600);
    renameSync(tmp, path);
  } catch (err) {
    try {
      unlinkSync(tmp);
    } catch {
      // tmp was never created; nothing to clean up
    }
    throw err;
  }
}

function validEntry(token, descriptor) {
  if (typeof token !== "string" || token.length < MIN_TOKEN_LENGTH || /\s/.test(token)) return null;
  if (typeof descriptor !== "object" || descriptor === null || Array.isArray(descriptor)) return null;
  const kind = descriptor.kind;
  if (kind !== "human" && kind !== "member") return null;
  const id = descriptor.id;
  if (typeof id !== "string") return null;
  const prefix = kind === "human" ? "multica:user:" : "multica:agent:";
  if (!id.startsWith(prefix) || !UUID_RE.test(id.slice(prefix.length))) return null;
  const rawOwner = descriptor.isOwner;
  if (rawOwner !== undefined && typeof rawOwner !== "boolean") return null;
  if (rawOwner === true && kind !== "human") return null;
  return { kind, id, token };
}

if (!existsSync(source)) {
  writeJson0600(humanOut, {});
  writeJson0600(agentOut, {});
  process.stderr.write("moct-token-files: no token store at source; wrote empty credential maps\n");
  process.exit(0);
}

let parsed;
try {
  parsed = JSON.parse(readFileSync(source, "utf8"));
} catch {
  process.stderr.write("moct-token-files: token store is not valid JSON; refusing to derive\n");
  process.exit(1);
}
if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
  process.stderr.write("moct-token-files: token store must be a JSON object; refusing to derive\n");
  process.exit(1);
}

const humans = {};
const agents = {};
const seen = new Set();
let rejected = 0;
for (const [token, descriptor] of Object.entries(parsed)) {
  const entry = validEntry(token, descriptor);
  if (entry === null) {
    rejected += 1;
    continue;
  }
  if (seen.has(entry.id)) {
    rejected += 1;
    continue;
  }
  seen.add(entry.id);
  if (entry.kind === "human") humans[entry.id] = entry.token;
  else agents[entry.id] = entry.token;
}
if (rejected > 0) {
  process.stderr.write(`moct-token-files: skipped ${rejected} invalid or duplicate token ${rejected === 1 ? "entry" : "entries"}\n`);
}

writeJson0600(humanOut, humans);
writeJson0600(agentOut, agents);
