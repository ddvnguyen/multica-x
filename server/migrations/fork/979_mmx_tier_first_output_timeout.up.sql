-- M-1089: nullable per-tier first-output timeout.
ALTER TABLE model_tier
    ADD COLUMN first_output_timeout_sec INTEGER
    CHECK (first_output_timeout_sec IS NULL OR first_output_timeout_sec > 0);
