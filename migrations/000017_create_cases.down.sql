-- The order of these statements, and of the tables in the DROP, matters. Another
-- order can deadlock or break a foreign key when a delivery or withdrawal is running.
SELECT 1 FROM event_subscriptions WHERE subscriber = 'operations-cases' FOR UPDATE;
-- A kept position would skip the events behind the cases dropped below.
DELETE FROM event_deliveries_parked WHERE subscriber = 'operations-cases';
DELETE FROM event_subscriptions WHERE subscriber = 'operations-cases';
DROP TABLE IF EXISTS case_events, cases, case_entries;
