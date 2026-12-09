-- migrate:up
ALTER TABLE orders ADD COLUMN gift_note text;
ALTER TABLE orders ADD COLUMN delivery_note text;

-- migrate:down
ALTER TABLE orders DROP COLUMN delivery_note, DROP COLUMN gift_note;
