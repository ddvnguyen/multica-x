-- M-709: an ask card may opt in to applying its declared defaults when the
-- Owner does not answer in time. 'wait' is the safe default: the card stays
-- open until the Owner answers, with no agent run on timeout. 'auto_approve'
-- requires every question to declare a default option (validated at the edge)
-- and is resolved atomically by the timeout sweeper as answered_by_type
-- 'auto_default'.
ALTER TABLE agent_question_card
    ADD COLUMN timeout_action TEXT NOT NULL DEFAULT 'wait'
        CHECK (timeout_action IN ('wait', 'auto_approve'));

ALTER TABLE agent_question_card
    ADD COLUMN timeout_seconds INT
        CHECK (timeout_seconds IS NULL OR (timeout_seconds >= 60 AND timeout_seconds <= 86400));
