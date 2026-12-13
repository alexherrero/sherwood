-- 0013: what a sale's shares cost (task 009).
--
-- A sell fill records the average cost per share of the shares it sold, as
-- the strategy's book held them just before: the strategy's own shares, or
-- the unassigned book's when the strategy held none. A strategy's win rate
-- counts the sells whose price beat that cost. Buys, and sells recorded
-- before this migration, have none.

ALTER TABLE fills ADD COLUMN cost TEXT
    CHECK (cost IS NULL OR (length(cost) BETWEEN 1 AND 64 AND cost GLOB '[0-9]*' AND cost NOT GLOB '*[^0-9.]*'
           AND cost NOT GLOB '*.*.*' AND cost NOT GLOB '*.'));
