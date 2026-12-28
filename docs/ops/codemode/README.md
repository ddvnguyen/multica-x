# CodeMode for agy (read-only) — runbook

One JS tool loop (`node codemode.mjs run`) instead of N single-purpose tool calls,
mounted as an agy **plugin** so the agent profile and the runner skill ship together.

## Where everything lives

| Path | What |
| --- | --- |
| `~/.gemini/config/plugins/codemode/` | plugin: `plugin.json`, `agents/codemode.md` (read-only), `agents/codemode-dev.md` (write-capable: explicit `tools:` incl. `write_file`/`edit_file`; MCP tools are auto-added, and listing them or omitting `tools:` breaks/changes the set), `skills/codemode-runner/SKILL.md` |
| `/mnt/workspace/codemode-runner/codemode.mjs` | runner CLI (`doctor`, `tools`, `search`, `run`) |
| `/mnt/workspace/codemode-runner/node_modules/` | `@utcp/code-mode@1.2.13`, `@utcp/direct-call@1.1.1`, `isolated-vm@6.2.0` |
| `/mnt/workspace/codemode-runner/logs/audit.jsonl` | one line per `run`/`search`/`doctor` (snippet head, duration, output size) |
| `/mnt/workspace/codemode-runner/.npm-cache/` | npm cache (never `/tmp`, never the root disk) |

Node **24** is required (`isolated-vm` has prebuilds only for ABI 127/137).
`/home/ddv/.nvm/versions/node/v24.15.0/bin` is the pinned interpreter; override with
`CODEMODE_NODE_BIN`.

## Install / verify / remove

```bash
bash install.sh              # idempotent: runner + plugin + registry check + doctor
bash install.sh --check      # doctor only
bash uninstall.sh            # removes ONLY the plugin dir and the runner
```

`install.sh` fails loudly if `agy agents` does not list `codemode`.

## Read-only manuals

| Call | Backing command | Env override |
| --- | --- | --- |
| `multica.multica_issue({issue_id})` | `multica issue get` | `CODEMODE_MULTICA_CMD` |
| `multica.multica_comments({issue_id, tail, roots_only})` | `multica issue comment list` | `CODEMODE_MULTICA_CMD` |
| `pg.pg_query({sql})` | `podman exec -i multica_postgres_1 psql -U multica -d multica` | `CODEMODE_PG_CMD` |
| `moct.mem_search({query, limit})` | MCP `tools/call memory_search` | `CODEMODE_MOCT_MCP_URL` |

Every call runs through `execFile` (no shell), a fixed env allowlist, cwd
`/mnt/workspace`, 120 s timeout, and 60 KB output clip. SQL is wrapped in
`BEGIN READ ONLY; …; COMMIT;` and rejected unless it is a single
`select|with|show|explain|table` statement.

### Adding a manual

1. Add an entry to `TOOLS` in `runner/codemode.mjs` with `manual`, `name`,
   `description`, `handler(...positionalArgs)` — the UTCP direct-call protocol
   passes arguments **positionally**, in the order declared in `schemaFor()`.
2. Add that manual name to `MANUALS` if it is new, and to `schemaFor()`.
3. Update `agents/codemode.md` and the skill table.
4. `bash install.sh --check` → all PASS, then re-run the pilot gate if the change
   is more than a new read-only tool.

## Rollback

```bash
bash uninstall.sh                 # plugin + runner gone; agy is back to its 3 builtin agents
```

If the plugin was set on an agent, clear the pilot flag (person only — the server
rejects `custom_args` writes from an agent run):

```bash
multica agent update <agent-uuid> --custom-args '[]'
```

## Known limits

- Sandbox is **JS only** (no TypeScript syntax, no `import`, no `fetch`, no `fs`,
  no `child_process`); the isolate is `isolated-vm`.
- Bun cannot run this: `@utcp/code-mode` → `isolated-vm` has no bun ABI build.
- `moct.mem_search` needs `CODEMODE_MOCT_MCP_URL`; unset = SKIP in `doctor`.
- The definition must exist on the host that runs agy **before** an agent is
  pointed at it, or the run fails with `error: unknown agent "codemode"`.
