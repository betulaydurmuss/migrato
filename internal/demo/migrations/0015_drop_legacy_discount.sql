-- The checkout stopped reading discount_cents in release 2026.11.
-- migrate:up
ALTER TABLE orders DROP COLUMN IF EXISTS discount_cents;
