-- migrate:up
ALTER TABLE customers ADD COLUMN phone text;
COMMENT ON COLUMN customers.phone IS 'E.164, optional';

-- migrate:down
ALTER TABLE customers DROP COLUMN phone;
