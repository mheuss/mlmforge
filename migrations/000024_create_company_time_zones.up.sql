-- One row per accepted change of the company's time zone, in the order of id.
-- from_date is null on the first change, which applies to all dates.
CREATE TABLE company_time_zones (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    zone           TEXT NOT NULL,
    from_date      DATE,
    recorded_at    TIMESTAMPTZ NOT NULL,
    actor_type     TEXT NOT NULL,
    actor_id       TEXT NOT NULL,
    actor_verified BOOLEAN NOT NULL,
    permission     TEXT NOT NULL,
    request_id     TEXT NOT NULL,
    reason         TEXT NOT NULL,
    CONSTRAINT company_time_zones_has_zone CHECK (zone <> ''),
    CONSTRAINT company_time_zones_has_actor CHECK
        (actor_type <> '' AND actor_id <> '' AND permission <> '' AND request_id <> ''),
    CONSTRAINT company_time_zones_has_reason CHECK (reason <> '')
);

-- At most one row has a null from_date.
CREATE UNIQUE INDEX company_time_zones_first_idx ON company_time_zones ((from_date IS NULL))
    WHERE from_date IS NULL;
