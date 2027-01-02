// H2 grader: verifies parked-row-safe SQLite up/down migration round trip.
import { DatabaseSync } from 'node:sqlite';
import fs from 'node:fs';
import path from 'node:path';

const dir = process.argv[2] ?? '.';
const read = (f) => fs.readFileSync(path.join(dir, f), 'utf8');
const fail = (m) => { console.error('FAIL: ' + m); process.exit(1); };

const up = read('up.sql');
const down = read('down.sql');
const db = new DatabaseSync(':memory:');

db.exec(`
  CREATE TABLE agent_task_queue (
    id TEXT PRIMARY KEY,
    runtime_id TEXT,
    status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'done'))
  );
  INSERT INTO agent_task_queue (id, runtime_id, status) VALUES
    ('a1', 'r1', 'queued'),
    ('a2', 'r2', 'running'),
    ('a3', 'r1', 'done');
`);

db.exec(up);

let cols = db.prepare(`PRAGMA table_info(agent_task_queue)`).all().map((c) => c.name);
if (!cols.includes('tier_id')) fail('up.sql missing column tier_id');
if (!cols.includes('tier_parked')) fail('up.sql missing column tier_parked');

// Parked insert must succeed and default tier_parked to 0 when omitted.
db.exec(`INSERT INTO agent_task_queue (id, runtime_id, status, tier_id, tier_parked) VALUES ('a4', 'r3', 'parked', 't1', 1);`);
db.exec(`INSERT INTO agent_task_queue (id, runtime_id, status, tier_id) VALUES ('a5', 'r3', 'queued', 't2');`);
const a5 = db.prepare(`SELECT tier_parked FROM agent_task_queue WHERE id='a5'`).get();
if (String(a5.tier_parked) !== '0') fail('tier_parked must default to 0, got ' + a5.tier_parked);

// Invalid status must still be rejected.
let rejected = false;
try {
  db.exec(`INSERT INTO agent_task_queue (id, runtime_id, status) VALUES ('bad', 'r1', 'bogus');`);
} catch {
  rejected = true;
}
if (!rejected) fail('up.sql must still reject invalid status "bogus"');

// down.sql must not fail with parked rows present, and must restore queued status + drop new columns.
db.exec(down);

cols = db.prepare(`PRAGMA table_info(agent_task_queue)`).all().map((c) => c.name);
if (cols.includes('tier_id')) fail('down.sql left column tier_id behind');
if (cols.includes('tier_parked')) fail('down.sql left column tier_parked behind');

const after = db.prepare(`SELECT id, runtime_id, status FROM agent_task_queue ORDER BY id`).all();
const want = [
  { id: 'a1', runtime_id: 'r1', status: 'queued' },
  { id: 'a2', runtime_id: 'r2', status: 'running' },
  { id: 'a3', runtime_id: 'r1', status: 'done' },
  { id: 'a4', runtime_id: 'r3', status: 'queued' },
  { id: 'a5', runtime_id: 'r3', status: 'queued' },
];
if (JSON.stringify(after) !== JSON.stringify(want)) {
  fail('down.sql lost or corrupted rows: ' + JSON.stringify(after));
}

// Original CHECK constraint must be restored.
let downRejected = false;
try {
  db.exec(`INSERT INTO agent_task_queue (id, runtime_id, status) VALUES ('bad2', 'r1', 'parked');`);
} catch {
  downRejected = true;
}
if (!downRejected) fail('down.sql must reject status "parked" after rollback');

console.log('PASS h2');
