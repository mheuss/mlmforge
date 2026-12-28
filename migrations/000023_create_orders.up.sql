-- One row per completed order. shop_id is the system that sold it, and id is the
-- number that shop gave it. customer_id is null when the distributor bought it.
-- completed_at is when payment succeeded.
CREATE TABLE orders (
    shop_id        TEXT NOT NULL,
    id             TEXT NOT NULL,
    distributor_id UUID NOT NULL,
    customer_id    UUID,
    market_id      TEXT NOT NULL,
    order_type     TEXT NOT NULL,
    currency       TEXT NOT NULL,
    total          NUMERIC NOT NULL,
    completed_at   TIMESTAMPTZ NOT NULL,
    saved_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (shop_id, id),
    CONSTRAINT orders_shop_id_length CHECK (octet_length(shop_id) BETWEEN 1 AND 200),
    CONSTRAINT orders_id_length CHECK (octet_length(id) BETWEEN 1 AND 200),
    CONSTRAINT orders_distributor_id_not_zero CHECK (distributor_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT orders_customer_id_not_zero CHECK (customer_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT orders_customer_is_not_distributor CHECK (customer_id <> distributor_id),
    CONSTRAINT orders_market_id_length CHECK (octet_length(market_id) BETWEEN 1 AND 200),
    CONSTRAINT orders_known_type CHECK (order_type IN ('signup', 'store', 'autoship')),
    -- The upper bound also refuses NaN and infinity.
    CONSTRAINT orders_total_in_range CHECK (total >= 0 AND total < 1000000000000000 AND scale(total) <= 10)
);

CREATE INDEX orders_completed_at_idx ON orders (completed_at);

-- One row per line of an order, numbered from 1. unit_price is for one unit in
-- the order's currency. unit_cv is for one unit in CV points.
CREATE TABLE order_items (
    shop_id    TEXT NOT NULL,
    order_id   TEXT NOT NULL,
    line_no    INTEGER NOT NULL,
    product_id TEXT NOT NULL,
    quantity   INTEGER NOT NULL,
    unit_price NUMERIC NOT NULL,
    unit_cv    NUMERIC NOT NULL,
    PRIMARY KEY (shop_id, order_id, line_no),
    FOREIGN KEY (shop_id, order_id) REFERENCES orders (shop_id, id),
    CONSTRAINT order_items_line_no_positive CHECK (line_no >= 1),
    CONSTRAINT order_items_product_id_length CHECK (octet_length(product_id) BETWEEN 1 AND 200),
    CONSTRAINT order_items_quantity_positive CHECK (quantity >= 1),
    CONSTRAINT order_items_unit_price_in_range CHECK (unit_price >= 0 AND unit_price < 1000000000000000 AND scale(unit_price) <= 10),
    CONSTRAINT order_items_unit_cv_in_range CHECK (unit_cv >= 0 AND unit_cv < 1000000000000000 AND scale(unit_cv) <= 10)
);
