-- The limits of yours that an approval overrode, one check name to a line, or
-- NULL. It is set as an order is approved and cleared when the order is
-- declined or waits again, so an override never outlives the approval it came
-- with.
ALTER TABLE orders ADD COLUMN overrides TEXT CHECK (overrides IS NULL OR overrides <> '');
