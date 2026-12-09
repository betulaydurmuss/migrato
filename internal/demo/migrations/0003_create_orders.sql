-- migrate:up
CREATE TABLE orders (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint NOT NULL REFERENCES customers (id),
    status text NOT NULL DEFAULT 'cart',
    total_cents integer NOT NULL DEFAULT 0,
    placed_at timestamptz
);

-- migrate:down
DROP TABLE orders;
