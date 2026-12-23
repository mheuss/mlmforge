-- With this row gone, the subscriber reads every saved event again. Its cases
-- are dropped below, so a kept position would lose them.
DELETE FROM event_deliveries_parked WHERE subscriber = 'operations-cases';
DELETE FROM event_subscriptions WHERE subscriber = 'operations-cases';
DROP TABLE IF EXISTS case_events;
DROP TABLE IF EXISTS case_entries;
DROP TABLE IF EXISTS cases;
