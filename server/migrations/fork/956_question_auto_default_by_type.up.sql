-- M-833: The timeout sweeper records auto_default answers for opt-in auto_approve
-- cards. Migration 888 restricted answered_by_type to ('member', 'agent'); add
-- 'auto_default' to the CHECK constraint so the sweeper's write is valid.
ALTER TABLE agent_question_card DROP CONSTRAINT IF EXISTS agent_question_card_answered_by_type_check;
ALTER TABLE agent_question_card ADD CONSTRAINT agent_question_card_answered_by_type_check
    CHECK (answered_by_type IN ('member', 'agent', 'auto_default'));