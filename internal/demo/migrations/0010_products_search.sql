-- migrate:no-transaction
-- migrate:up
CREATE INDEX CONCURRENTLY IF NOT EXISTS products_title_search_idx
    ON products USING gin (to_tsvector('simple', title));

-- migrate:down
DROP INDEX CONCURRENTLY IF EXISTS products_title_search_idx;
