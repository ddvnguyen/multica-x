-- M-712: owner-only, per-agent opt-ins for runs a person prompted.
-- allow_human_triggered_admin lets such a run use a curated set of admin routes
-- (capped at the role of the people behind it); allow_cross_workspace lets it
-- target another workspace all of those people belong to. Both default off, so
-- every existing agent keeps the fail-closed behaviour.
ALTER TABLE agent
    ADD COLUMN allow_human_triggered_admin BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN allow_cross_workspace BOOLEAN NOT NULL DEFAULT FALSE;
