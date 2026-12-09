-- The customer page lists orders by customer; this was a sequential scan.
-- migrate:no-transaction
-- migrate:up
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_customer_idx ON orders (customer_id, placed_at DESC);

-- migrate:down
DROP INDEX CONCURRENTLY IF EXISTS orders_customer_idx;
