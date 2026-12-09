-- migrate:up
ALTER TABLE orders ADD COLUMN shipped_at timestamptz;
UPDATE orders SET shipped_at = placed_at WHERE status = 'shipped';
ALTER TABLE orders ALTER COLUMN placed_at SET NOT NULL;
CREATE INDEX orders_shipped_idx ON orders (shipped_at);

-- migrate:down
DROP INDEX orders_shipped_idx;
ALTER TABLE orders ALTER COLUMN placed_at DROP NOT NULL;
ALTER TABLE orders DROP COLUMN shipped_at;
