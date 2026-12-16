@AGENTS.md

## Fork migration ownership (M-960)

- Fork migrations live under `server/migrations/fork/`. Upstream migrations stay
  directly under `server/migrations/`.
- New MMX state goes in MMX-owned tables created by migrations under
  `server/migrations/fork/`, not as new columns on upstream tables.
- `forkMigrationRenames` in `server/cmd/migrate/migrate_fork_renumber.go` is
  frozen: no further renumbering. Future fork migrations continue sequentially
  (`952_*`...) inside `server/migrations/fork/`.
