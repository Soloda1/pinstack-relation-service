DROP INDEX idx_outbox_next_attempt;

ALTER TABLE outbox
    DROP COLUMN next_attempt_at,
    DROP COLUMN attempt;
