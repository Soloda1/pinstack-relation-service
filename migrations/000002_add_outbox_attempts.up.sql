ALTER TABLE outbox
    ADD COLUMN attempt BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE INDEX idx_outbox_next_attempt
    ON outbox (next_attempt_at, id)
    WHERE status IN ('new', 'pending', 'error');
