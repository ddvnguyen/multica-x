@AGENTS.md

## Fork migrations

Upstream schema changes live in `server/migrations/`; MMX-owned schema changes
live in `server/migrations/fork/` and continue sequentially from `952_*`.
`migrations.Files` applies upstream files first and fork files second, reversing
that order for rollback. The renumber ledger in
`server/cmd/migrate/migrate_fork_renumber.go` is frozen: never renumber a
migration or add a new generation to it.

Own-table rule: put new MMX state in MMX-owned tables created by migrations
under `server/migrations/fork/`, not in new columns on upstream tables.
