# Fork and upstream

Verified against `multica-moct` at `7bbd76fff`; upstream base is `v0.17.4`
(`62f74502cde24882c5cced6ee8d96310112c1274`, M-953 A1 / PR #703). The v0.16.1
sync (`c0409c266`) landed 2026-12-17 (M-963, PR2).

`packages/dsh-plugin/FORK.md` "Bases" records upstream `v0.17.4`, the plugin's
fork base commit and `multica-moct` as the target branch. The current fork has
changes across the daemon, handlers, MOCT client and dsh plugin; inspect the
actual diff before a sync rather than assuming a fixed list of files. The
upstream sync runbook lists fork-owned conflict areas, including daemon,
handler, data layer, plugin and UI (`docs/fork-sync.md`); the seam itself is in
`server/internal/moct/`.

## Migrations

Upstream migrations stay in `server/migrations/`; every migration owned by this
fork lives in `server/migrations/fork/`. The loader (`migrations.Files`) applies
upstream files first and fork files second, and rolls them back in reverse, so
moving the fork files did not change apply order or any `schema_migrations`
stem. The fork directory is a separate number series continuing from `952_*`;
the renumber ledger (`forkMigrationRenames` in
`server/cmd/migrate/migrate_fork_renumber.go`) is frozen and exists only so
databases that recorded a historical stem can still upgrade. A sync never
renumbers a migration again.

Own-table rule: new MMX state goes in MMX-owned tables created by migrations
under `server/migrations/fork/`, not in new columns on upstream tables. Keeping
upstream tables untouched lets a sync take upstream schema changes without
fork conflict.
Exception: altering a constraint on a column the fork itself added may be
listed in `scripts/check-fork-migration-guard.mjs` with Architect approval.

Before merging a PR that adds migrations, run the fork-owned migration-number
check against a freshly fetched `origin/multica-moct` (checks both
`server/migrations/` and `server/migrations/fork/` plus cross-directory stem
uniqueness, mirrored in `.github/workflows/mmx-migration-numbers.yml`):

```bash
git fetch origin multica-moct
node scripts/check-migration-numbers-mmx.mjs
```

## Sync and record a base

The existing [fork sync runbook](../fork-sync.md) documents prerequisites,
conflict handling, tests and the PR target. Its script supports a read-only
check and a merge branch (`scripts/fork-sync/sync-upstream.sh:5-6,22-32`).
Review the runbook's operational constraints before running it; the check
may fetch unless configured otherwise.

### v0.16.1 sync record (M-963)

Adopted from upstream `v0.16.1`: runtime-instance retire for drained offline
custom runtimes (`f5f746b4e`), single per-daemon HTTP heartbeat at
server-set interval (`10f447531`, metrics in `a972c85fe`), watcher-gated
transcripts with server-set report interval (`66dd112f5`, `0722a6d7f`,
`d2c25eb1e`), and upstream migrations `814`–`832` (fork migrations remain
`952_*` and up under `server/migrations/fork/`). The schema upgrade-path
test (`server/cmd/migrate/fork_upgrade_path_test.go`) migrates at the
pre-sync state, inserts a `freebuff` runtime profile, upgrades to HEAD,
and asserts fork families in `runtime_profile_protocol_family_check`
survive; its static guard fails if a future upstream migration restates
that constraint after the fork union (`895_*`).

Deliberate fork divergences kept through this sync: Managed Bot checkout
identity plumbing from upstream `health.go` is not adopted (the fork
`health.go` from the v0.15.0 sync stands; there is no
`managed_repo_token.go` in the daemon, and the upstream handler token
endpoint is unused by the fork daemon). The Inbox bar moved upstream from
the composer dock to the issue header (new `inbox.bar({openMoreMenu,
guest})` host API); the fork dock slot was not restored, only
`COMPOSER_DOCK_GAP` was kept for the timeline scroll offset. The
upstream Activity tab rework (MUL-11089) replaces fork M-944's
newest-first folded stream (fork test updated to the adopted behavior;
restoring the fork stream would be a separate flag). Claude async-launch
fork semantics (M-971) and the droid MCP strip-and-warn policy (M-673)
also stay over the upstream variants. Fork locale strings for the
`inbox` and `issues` namespaces live in the `moct` namespace (including
the M-1008 runs-timeline session keys and the M-1007 barrier-status
settings keys); the 14 older namespaces still carry fork keys under 312
legacy `FORK_OWNED_PREFIXES` entries in
`packages/views/locales/fork-owned-keys.ts` — draining those into `moct`
is a deferred mechanical follow-up, not part of this sync. The M-1007
barrier migration landed on the lane as `814_barrier_closing_statuses`
(PR #601); it moved to the fork series as
`962_barrier_closing_statuses` with a renumber-ledger entry, since
upstream `v0.16.1` spends 814 on `lark_app_connection` (and #603 took
the first free fork number, 959, for `tier_cost_models`).

When the rendering base moves, update `packages/dsh-plugin/FORK.md` in the
same change as the island adaptation. Its policy calls for plugin tests,
lint and a workspace build (`packages/dsh-plugin/FORK.md:59-71`). The public
fork entry and stylesheet are governed by the same file
(`packages/dsh-plugin/FORK.md:21-31`).

## Unverified

- The recorded `v0.6.5` label was not independently verified against an upstream tag.
- No upstream sync or conflict resolution was run during this audit.
