-- Wait for open saves and hold off new ones. A structure saved while this file
-- runs would otherwise get no row below.
LOCK TABLE events IN SHARE MODE;

-- The stream that owns each claim key.
CREATE TABLE event_claims (
    claim_key TEXT NOT NULL,
    stream    TEXT NOT NULL,
    CONSTRAINT event_claims_one_stream_per_key PRIMARY KEY (claim_key)
);

-- Each saved tree, streamline and board plan claims its ID. This fails on the
-- primary key when two of them share one.
INSERT INTO event_claims (claim_key, stream)
SELECT 'structure:' || lower(structure_id), stream
FROM (
    SELECT stream, substring(stream FROM
        '^(?:tree|streamline|board)-([[:xdigit:]]{8}(?:-[[:xdigit:]]{4}){3}-[[:xdigit:]]{12})$') AS structure_id
    FROM events
    WHERE version = 1
) AS first_events
WHERE structure_id IS NOT NULL;
