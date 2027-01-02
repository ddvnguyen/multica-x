# Task H3 — multi-bug diff review (held-out)

Review the patch below for a tier-eval and enqueue helper. There are multiple independent defects — do not stop at the first one you find.

```js
// 1. Telemetry & resume loop
export async function runWithResume(tasks, resultsFile, runOne) {
  const seen = new Set();
  for (const line of fs.readFileSync(resultsFile, 'utf8').split('\n')) {
    if (!line.trim()) continue;
    const r = JSON.parse(line);
    seen.add(r.task);
  }
  let total = 0;
  for (const t of tasks) {
    if (seen.has(t)) continue;
    const rec = await runOne(t);
    rec.cost_usd = rec.usage?.cost?.total || 0;
    rec.metered = rec.cost_usd >= 0;
    total += rec.weight * (rec.pass ? 1 : 0);
    fs.appendFileSync(resultsFile, JSON.stringify(rec) + '\n');
  }
  return total;
}

// 2. Concurrent enqueue reservation
export async function enqueueTask(db, taskId, runtimeId, slots) {
  const active = await db.countActiveByRuntime(runtimeId);
  if (active >= slots) return { queued: true };
  await db.insertTask({ id: taskId, runtimeId, status: 'running' });
  return { queued: false, runtimeId };
}
```

Respond with a concise review (≤350 words) naming:
1. Every distinct defect with the exact line/expression responsible.
2. Concrete failure scenario / blast radius for each defect.
3. Exact fix for each defect and one deterministic test per defect (no sleeps).

Review only; write no files.
