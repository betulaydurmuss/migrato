-- The foreign key is added NOT VALID so it does not scan orders under a
-- lock; 0009 validates it.
-- migrate:up
ALTER TABLE orders ADD COLUMN coupon_id bigint;
ALTER TABLE orders ADD CONSTRAINT orders_coupon_fk
    FOREIGN KEY (coupon_id) REFERENCES coupons (id) NOT VALID;

-- migrate:down
ALTER TABLE orders DROP CONSTRAINT orders_coupon_fk;
-- migrato:ignore drop-column
ALTER TABLE orders DROP COLUMN coupon_id;
