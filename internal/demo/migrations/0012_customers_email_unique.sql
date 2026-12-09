-- Built concurrently, so sign-ups keep working while it builds. Lower
-- case, because people type their address both ways.
-- migrate:no-transaction
-- migrate:up
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS customers_email_key ON customers (lower(email));

-- migrate:down
DROP INDEX CONCURRENTLY IF EXISTS customers_email_key;
