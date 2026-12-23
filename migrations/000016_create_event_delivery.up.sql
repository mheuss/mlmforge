-- One row per subscriber: the position of the last event handled or parked, and when a run last reached its end.
CREATE TABLE event_subscriptions (
    subscriber       TEXT PRIMARY KEY CHECK (subscriber <> ''),
    position         BIGINT NOT NULL CHECK (position >= 0),
    last_finished_at TIMESTAMPTZ
);

-- One row per event a subscriber did not handle at first. ordering_key is the
-- stream name after its first hyphen. An empty last_error means no failure text
-- was recorded.
CREATE TABLE event_deliveries_parked (
    subscriber   TEXT NOT NULL REFERENCES event_subscriptions (subscriber),
    event_id     UUID NOT NULL,
    ordering_key TEXT NOT NULL,
    position     BIGINT NOT NULL CHECK (position >= 1),
    state        TEXT NOT NULL CHECK (state IN ('not_ready', 'failed', 'blocked', 'resolved')),
    last_error   TEXT NOT NULL,
    parked_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    resolved_at  TIMESTAMPTZ,
    PRIMARY KEY (subscriber, event_id),
    CHECK ((state = 'resolved') = (resolved_at IS NOT NULL))
);

CREATE INDEX idx_event_deliveries_parked_open
    ON event_deliveries_parked (subscriber, ordering_key, position)
    WHERE state <> 'resolved';
