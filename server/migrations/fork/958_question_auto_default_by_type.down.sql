-- Reverse: restore the original ('member', 'agent') constraint.
ALTER TABLE agent_question_card DROP CONSTRAINT IF EXISTS agent_question_card_answered_by_type_check;
ALTER TABLE agent_question_card ADD CONSTRAINT agent_question_card_answered_by_type_check
    CHECK (answered_by_type IN ('member', 'agent'));