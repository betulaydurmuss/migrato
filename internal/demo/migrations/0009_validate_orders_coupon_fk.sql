-- migrate:up
ALTER TABLE orders VALIDATE CONSTRAINT orders_coupon_fk;

-- migrate:down
-- Nothing to undo: a validated constraint is the same constraint.
-- migrato:ignore irreversible
