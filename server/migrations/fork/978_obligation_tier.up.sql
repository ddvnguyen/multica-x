-- M-359: one comment mention may resolve the same agent into several tier slots.
-- Obligations are keyed by the agent+tier slot (empty tier = zero UUID), matching
-- the task pending/merge slot key.
ALTER TABLE comment_delivery_obligation
    ADD COLUMN IF NOT EXISTS tier_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
