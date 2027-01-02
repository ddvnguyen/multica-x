# Task H2 — parked-row-safe SQLite migration pair (held-out)

Work in the current directory. Write exactly TWO files: `up.sql` and `down.sql` (SQLite 3.x). No other files, no network.

## Starting schema

```sql
CREATE TABLE agent_task_queue (
  id TEXT PRIMARY KEY,
  runtime_id TEXT,
  status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'done'))
);
```

Pre-existing rows may exist in any of those statuses.

## Requirements

1. `up.sql` must introduce:
   - a nullable `tier_id TEXT` column,
   - a `tier_parked INTEGER NOT NULL DEFAULT 0` column,
   - a `CHECK` or equivalent constraint so `status` also allows `'parked'` while preserving existing rows and still rejecting invalid statuses (e.g. `'bogus'`).
2. After `up.sql`, inserting a row with `status = 'parked'`, `tier_id = 't1'`, `tier_parked = 1` must succeed, and omitting `tier_parked` must default to `0`.
3. `down.sql` must cleanly roll back to the original schema and **must NOT fail** even when parked rows exist in the table. Parked rows must be transitioned back to `status = 'queued'` (not deleted) before the original `CHECK (status IN ('queued', 'running', 'done'))` constraint is re-applied, and `tier_id` and `tier_parked` must be removed.
4. No rows may be lost during the `up.sql` -> inserts/updates -> `down.sql` round trip.

Write `up.sql` and `down.sql`, then stop.
