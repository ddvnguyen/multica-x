# Freebuff Desktop accounts (M-153)

An agent on a freebuff-desktop runtime can run against a chosen Freebuff
Desktop account, any enabled account, or none. Accounts are per workspace.

## Concepts

- **Account**: a per-workspace record describing one Freebuff Desktop login.
  Fields: `id`, `provider` (`freebuff-desktop`), `label` (unique per
  workspace), `endpoint` (http(s) URL of the desktop server), `credential_ref`,
  `enabled`.
- **credential_ref**: never a secret. A name the daemon resolves on its own
  machine (a state directory, token file path, ...). Multica stores only the
  reference; it is returned to workspace owners and admins only.
- **Account mode** on an agent (`account_mode` / `account_id`):
  - `default`: no account; the runtime's own configuration applies.
  - `specific`: one named account. `account_id` is required.
  - `any`: any enabled account; the server picks one per run.

  Accounts need a freebuff-desktop runtime (a custom runtime profile with
  `protocol_family=codebuddy`). The server rejects any other runtime with 400,
  and switching an agent to such a runtime in the UI resets the account to
  `default`. An account must belong to the agent's workspace, be enabled and
  have provider `freebuff-desktop`.
- **Lease**: each account runs one task at a time. At claim time
  (`ClaimTaskForRuntime`) a task whose account is busy (another task `running`
  or `dispatched` on it) stays queued instead of being claimed. For `any` the
  task waits only while *every* enabled account is busy; otherwise the least
  busy account is chosen and recorded on the task (`agent_task_queue.account_id`).
  A `specific` account that was deleted or disabled fails the task with
  `account_unavailable`. If the lease lookup itself errors, the claim proceeds
  (a bridge-side single-run lock is the backstop).

## API

Base `/api/workspaces/{workspaceId}`. Members read; owners and admins write.

| Method | Path | Notes |
|---|---|---|
| GET | `/accounts` | list; `credential_ref` only for owner/admin |
| POST | `/accounts` | `{label, endpoint?, credential_ref?, enabled?}`; 400 on empty label / non-http(s) endpoint / unknown provider, 409 on duplicate label |
| PATCH/PUT | `/accounts/{accountId}` | partial update; label may not be emptied |
| DELETE | `/accounts/{accountId}` | agents bound to it are demoted to `default` in the same transaction |

Agent create/update accept `account_mode` and `account_id`. An update that
mentions neither leaves the account alone; moving off `specific` clears the id.

The CLI mirrors those two fields on `agent update` (owners/admins, or the
agent's owner):

```
multica agent update <agentId> --account-mode specific --account-id <accountId>
multica agent update <agentId> --account-mode any
multica agent update <agentId> --account-mode default
```

The id must be sent together with `specific`; sending it with `default`/`any`
is rejected locally, and `specific` without an id is rejected before the
request. `--account-id` on its own re-pins within the stored mode.

Model discovery: `POST /runtimes/{id}/models?account=default|all|<accountId>`.
`all` unions the models of every enabled account. Catalogs are cached per
runtime and scope (bare `runtimeID` for default, `runtimeID:<scope>` otherwise).

## Model discovery contract

The server sends the daemon the account list (id, label, endpoint,
credential_ref) with the model-list request. The daemon runs discovery once per
account with that account's env (`FREEBUFF_DESKTOP_URL`,
`FREEBUFF_DESKTOP_CREDENTIAL_REF`, `FREEBUFF_DESKTOP_LAUNCH_ID`) set on the
subprocess only, via `agent.Command.Env`; it never mutates its own process env.
For a freebuff-desktop command (binary name starting `freebuff-desktop`, or
`FREEBUFF_DESKTOP_URL` in the env) discovery runs `<bridge> --list-models
--json` instead of ACP.

Each model in the union carries `account_ids` / `account_labels`; the picker
shows models for the selected scope. One account failing does not hide the
others; only when every account fails is an error returned, naming them.

A daemon-managed instance only answers `/api/*` with the launch id the daemon
chose for it, so the bridge MUST send `x-freebuff-launch-id` on every request,
including the discovery ones. A bridge that omits it is rejected with 401, and
every account scoped to a managed instance reports as failed — which the picker
shows as "no models" with nothing naming the real cause. When auditing a
picker that lists nothing, run `<bridge> --list-models --json` with the
account's `FREEBUFF_DESKTOP_URL` and `FREEBUFF_DESKTOP_LAUNCH_ID` before
touching the server side.

## Run-time env contract

For `specific`/`any` the daemon injects `FREEBUFF_DESKTOP_URL` and
`FREEBUFF_DESKTOP_CREDENTIAL_REF` under the agent's `custom_env` (custom_env
wins on collision).

## Bridge contract (freebuff fork, `freebuff-desktop-bridge.mjs`)

- Reads `FREEBUFF_DESKTOP_URL` (fallback `FB_URL`, default
  `http://localhost:4320`) and `FREEBUFF_DESKTOP_CREDENTIAL_REF` (fallback
  `FB_HOME`) as its state directory. Without a reference the state lives in
  `FREEBUFF_DESKTOP_STATE_DIR`, else `./.freebuff-desktop`; there are no fixed
  host paths.
- `--list-models --json` prints `{models, supported}` after checking
  `GET /api/auth/status` on that account's endpoint. An unreachable or
  signed-out account exits non-zero with a reason, so it shows up as a failed
  account instead of advertising a model it cannot run. A 401/403 is reported
  as a rejected launch credential, not as "not signed in".
- The catalog is the desktop's own model picker: the first `state` event of
  `GET /api/events` carries it (`snapshot.freebuff.models`), and each entry is
  emitted as `{id, name, provider, description?, default?}` with the
  recommended model tagged `default`. Opaque ids (`m-096e75164d`) are why the
  UI must render `name`, not the id. Without a published catalog the single
  entry `freebuff-desktop` stands in.
- Otherwise it drives the desktop HTTP API and emits codebuddy stream-json on
  stdout, exit 0 on success.
- **Task context and isolation (M-215):** every bridge run creates a fresh
  thread and prepends `CODEBUDDY.md`. It does not adopt a supplied resume ID,
  scan existing threads, or stop an existing turn. Consequently a subsequent
  run does not resume the previous conversation. The per-run shim keeps the
  task-scoped Multica identity available to the agent.
- **System instruction (M-199):** references `CODEBUDDY.md` only, never
  `AGENTS.md`.
- Fork PR: https://github.com/ddvnguyen/freebuff/pull/1 (the `proxy.ts` hunks
  in it are the upstream sync that main was behind on, not bridge changes).

## UI

The Freebuff web proxy offers an account selector behind its existing password.
The account link displays the current selection; the default remains the web
server's existing profile. Switching affects this browser session, not the
account leased for Multica tasks. Existing sockets and event streams close when
the user switches, and the UI reloads for the selected account.

The daemon writes a mode-0600 registry under its profiles root, and the web
service resolves that root the same way (`FREEBUFF_PROFILES_DIR` when set, else
`~/.config/multica/freebuff`); set `FREEBUFF_WEB_REGISTRY` to an absolute path
when the two disagree. The web service must run as the same OS user. Use one
daemon per profiles directory: each replaces the directory's registry. Entries
are a hint and can lag daemon state: the proxy asks the live orchestrator's
`/healthz` for its launch ID and only routes when it matches, so a stale entry
reads as offline instead of being guessed at. `/healthz` also reports PID and
port, which are corroborated when present but not required — the launch ID is
random per launch and already rules out reuse. A malformed entry is skipped
rather than hiding the healthy ones. A missing registry leaves the default
profile available, and `FREEBUFF_WEB_REGISTRY=off` restores the single-profile
proxy. Never share the registry or its launch IDs.

- Runtime page, for a freebuff-desktop runtime: an **Accounts** card lists the
  workspace's accounts (everyone) and lets owners/admins add, enable/disable
  and delete them.
- Agent create dialog and agent inspector: an **Account** field (runtime
  default / each enabled account / any account), shown only for runtimes that
  can run accounts and once an account exists. The same choice scopes the model
  picker.

## Runtime profile setup

Create a runtime profile with `protocol_family=codebuddy` whose command is the
bridge (or `MULTICA_FREEBUFF_DESKTOP_PATH`). No Go registry change is needed.

## Deploy and upgrade runbook

1. Merge the PR into `multica-moct` (Claude Architect approval + CI green).
2. Open the stack PR `multica-moct → master`; the Owner approves it and the
   deploy.
3. Update the deployed Freebuff Desktop to the slimmer Linux build
   (commit `7807c228ed488496a7bc468aace868368fd605fa` (v0.0.196), ~121 MB RSS vs ~400 MB
   for the previous build). It drops the cloud-account-management endpoints
   Multica never used and keeps everything the bridge needs. Run headless under
   Bun: `FREEBUFF_WEB_SERVER=1 FREEBUFF_WEB_HOST=127.0.0.1 FREEBUFF_WEB_NO_AUTH=1
   bun orchestrator.js`. The Electron binary is ARM64; the orchestrator is
   plain Bun JS and runs on x86_64.
4. Install the reviewed bridge source from
   https://github.com/ddvnguyen/freebuff/pull/5 on the configured
   `freebuff-desktop` path; record the source commit and verify
   `--list-models --json` before deployment.
5. Deploy via `ddvnguyen/moct` `dsh-lane-deploy.yml` from `stable`.
6. Smoke test: add two accounts on the runtime page, bind one agent to each
   and one to `any`; check the model picker per account and one run per agent;
   with one account busy, a second task for it stays queued.

## Team runtime: one slot, one-hour sessions (M-256)

The freebuff runtime that runs this team's agents allows **one concurrent
run**. `Freebuff Engineer` and `Freebuff Agent` are two agents on that single
slot: their cards serialize. A card assigned to the second agent waits until
the running card ends; assigning both at once does not make them parallel, it
only makes the second one late.

Every open of a freebuff-desktop engine is a **1-hour session**. Idle time
inside the hour is lost credit, not banked, so the slot is fed with work that
fits in it: small scoped cards (30-60 minutes, with explicit acceptance
checks), chained one after another. A card too large for one session is cut
smaller before it is queued rather than started and abandoned.

Two mechanisms keep the slot fed, both from M-256: the hourly Leader checkup
autopilot pulls the next small card for an idle Freebuff agent from the epic
decision record, and the turn-end contract makes every run end by assigning or
waking the next card on the slot. A run must not end leaving the slot idle with
queued work behind it.

Failure fallback: a Freebuff run that fails with `404` on `POST /api/threads`,
an auth failure, or a quota failure is not retried on this runtime. The card is
reassigned to another live agent, and the slot takes a different card.

Related: the five-minute idle auto-close of a managed Desktop orchestrator is
the M-254 behavior recorded under Known limits below; the `POST /api/threads`
404 failure mode and its runner alignment work are M-295 and M-296.

## Runtime default account (M-203, Phase 2 of M-199)

`account_mode = "default"` used to mean "no account: the runtime's own
configuration applies". On a freebuff-desktop runtime it now means "the
runtime's pinned default account":

- The pin is `metadata.freebuff.default_account_id` on the runtime row — the
  same field the runtime page's freebuff block already had, no new column.
- Set it from the runtime page: `POST /api/runtimes/:id/freebuff-desktop/default`
  with `{"account_id": "<workspace_account id>"}`; an empty id clears it. The
  cards list shows a `Default` badge on the pinned account and a "make default"
  action per usable account.
- The write accepts only an account this runtime can run: enabled,
  `freebuff-desktop` provider, and for a daemon-managed account owned by this
  runtime and `connected`.
- The claim path re-checks the same rules and fails the claim closed
  (`account_unavailable`) when a pin names an account that is gone, disabled,
  disconnected or owned by another runtime, instead of silently running on the
  runtime's own configuration. An unset pin keeps the old behaviour.
- `specific` and `any` are untouched, and custom env still wins for the env
  knobs.
- The claim is still a check, not a held lock (see Known limits): two `default`
  agents on one pinned account can both pass the lease check in the same
  instant; the bridge's single-run handling is the backstop. Serialising
  `default` agents on the pinned account is not part of this phase.

## Known limits

- Discovery runs account by account (sequentially), so `all` takes the sum of
  the per-account times.
- The lease is a check at claim time, not a held lock: two claims for the same
  idle account in the same instant can both pass it. The bridge's own
  single-run handling is the backstop.
- DB-backed handler tests (CRUD authz, validation, lease) run in CI only.
- Memory: each account needs its own orchestrator process. Budget ~0.5 GB per
  account on the daemon host with the previous build, ~0.15 GB with the slimmer
  build. Remove idle accounts to free their process; `any`-mode agents do not
  need every account live.
- Idle auto-close (M-254): a managed Desktop orchestrator with no task
  reservation for 5 minutes (`freebuffDesktopIdleTimeout`) is stopped and
  removed from `registry.json`; the account state on disk and the server-side
  `connected` record are kept. The next task restarts it transparently. Only
  task start→end reservations refresh the idle clock — status polls and model
  discovery do not. Reserved, logging-in (`requested`/`awaiting_login`), busy,
  or `Active` accounts are never closed.
