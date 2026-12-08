---
name: codemode-runner
description: >-
  Use the read-only CodeMode runner instead of many single tool calls when a
  question spans several Multica issues/comments, engineer WIP state, MOCT memory
  or the tier/Postgres tables. Covers search → run, output size limits and the
  fail-safe when the runner is unavailable.
---

# CodeMode runner

The runner lives at `/mnt/workspace/codemode-runner/codemode.mjs` and executes a
JavaScript snippet in an isolated-vm sandbox with only read-only tools mounted.

## When to use it

Use codemode when the answer needs **more than two** reads, or a join across
sources:

- "scan issue X and its open threads, tell me what is blocking"
- "audit WIP for every active engineer" (agent list + issues per agent)
- "what does the tier table say right now" (Postgres read)
- "what do we remember about X" (MOCT memory)

Do **not** use it for a single file read, a single issue `get`, or anything
mutating. For one-shot reads the normal tools are cheaper.

## Workflow

1. Discover: `node /mnt/workspace/codemode-runner/codemode.mjs tools`
   (or `search "comment"`).
2. Shape the snippet: gather → filter → return a small object. Keep the result
   under ~40 lines; the runner clips output at 60 KB.
3. Run: `node … run <<'JS' … JS`.
4. Read the single JSON line. `ok:false` means the snippet threw — read
   `error`, fix, retry once.

```bash
node /mnt/workspace/codemode-runner/codemode.mjs run <<'JS'
const [a, b] = await Promise.all([
  multica.multica_issue({ issue_id: "M-773" }),
  multica.multica_comments({ issue_id: "M-773", tail: 5 }),
]);
return { status: JSON.parse(a.out).status, comments: b.out.length };
JS
```

## Limits

- JavaScript only (no TypeScript annotations, no `import`, no `fetch`, no `fs`,
  no `child_process`).
- Each tool call is a child process with a 120 s timeout; the whole snippet is
  capped at 60 s and 128 MB.
- Read-only SQL only: one `select|with|show|explain|table` statement; mutating
  keywords are rejected by the wrapper.

## Fail-safe

If `doctor` prints any `FAIL`, or the runner/node is missing, tell the user
"codemode unavailable: <reason>" and continue with the normal tools. Never
retry in a loop and never block a run on codemode.

## Rollback

`bash /mnt/workspace/codemode/uninstall.sh` removes the plugin directory and the
runner (see docs/ops/codemode/README.md).
