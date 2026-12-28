-- One row per refund. id is the ID the shop gave the refund. amount is 0 when
-- units came back and no money was given back. refunded_at is when the shop made
-- the refund. reason is free text and can be empty.
CREATE TABLE order_refunds (
    shop_id     TEXT NOT NULL,
    id          TEXT NOT NULL,
    order_id    TEXT NOT NULL,
    amount      NUMERIC NOT NULL,
    currency    TEXT NOT NULL,
    reason      TEXT NOT NULL,
    refunded_at TIMESTAMPTZ NOT NULL,
    saved_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (shop_id, id),
    CONSTRAINT order_refunds_order_key UNIQUE (shop_id, order_id, id),
    CONSTRAINT order_refunds_order_fkey FOREIGN KEY (shop_id, order_id) REFERENCES orders (shop_id, id),
    CONSTRAINT order_refunds_id_length CHECK (octet_length(id) BETWEEN 1 AND 200),
    -- The upper bound also refuses NaN and infinity.
    CONSTRAINT order_refunds_amount_in_range CHECK (amount >= 0 AND amount < 1000000000000000 AND scale(amount) <= 10),
    CONSTRAINT order_refunds_reason_length CHECK (octet_length(reason) <= 1000)
);

CREATE INDEX order_refunds_refunded_at_idx ON order_refunds (refunded_at);

-- One row per order line in a refund. line_no is the line's number on the order.
-- amount is for all units of the line. quantity is 0 when the buyer kept the
-- product.
CREATE TABLE order_refund_items (
    shop_id   TEXT NOT NULL,
    refund_id TEXT NOT NULL,
    order_id  TEXT NOT NULL,
    line_no   INTEGER NOT NULL,
    quantity  INTEGER NOT NULL,
    amount    NUMERIC NOT NULL,
    PRIMARY KEY (shop_id, refund_id, line_no),
    -- With order_id in both keys, an item can't name a line of another order
    -- than its refund does.
    CONSTRAINT order_refund_items_refund_fkey FOREIGN KEY (shop_id, order_id, refund_id) REFERENCES order_refunds (shop_id, order_id, id),
    CONSTRAINT order_refund_items_line_fkey FOREIGN KEY (shop_id, order_id, line_no) REFERENCES order_items (shop_id, order_id, line_no),
    CONSTRAINT order_refund_items_quantity_not_negative CHECK (quantity >= 0),
    CONSTRAINT order_refund_items_amount_in_range CHECK (amount >= 0 AND amount < 1000000000000000 AND scale(amount) <= 10),
    CONSTRAINT order_refund_items_not_empty CHECK (quantity <> 0 OR amount <> 0)
);

CREATE INDEX order_refund_items_line_idx ON order_refund_items (shop_id, order_id, line_no);

-- One row per chargeback. The payment gateway gives the dispute ID.
-- charged_back_at is when the dispute was opened. reason is free text and can be
-- empty.
CREATE TABLE order_chargebacks (
    shop_id            TEXT NOT NULL,
    gateway_dispute_id TEXT NOT NULL,
    order_id           TEXT NOT NULL,
    amount             NUMERIC NOT NULL,
    currency           TEXT NOT NULL,
    reason             TEXT NOT NULL,
    charged_back_at    TIMESTAMPTZ NOT NULL,
    saved_at           TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (shop_id, gateway_dispute_id),
    CONSTRAINT order_chargebacks_order_fkey FOREIGN KEY (shop_id, order_id) REFERENCES orders (shop_id, id),
    CONSTRAINT order_chargebacks_dispute_id_length CHECK (octet_length(gateway_dispute_id) BETWEEN 1 AND 200),
    CONSTRAINT order_chargebacks_amount_in_range CHECK (amount > 0 AND amount < 1000000000000000 AND scale(amount) <= 10),
    CONSTRAINT order_chargebacks_reason_length CHECK (octet_length(reason) <= 1000)
);

CREATE INDEX order_chargebacks_charged_back_at_idx ON order_chargebacks (charged_back_at);
