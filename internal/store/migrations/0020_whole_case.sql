-- The whole case for a candidate, as the research job wrote it and feed.Check
-- passed it: why the stock came up, what is strong and weak about it, and the
-- company's figures, as JSON (internal/feed.Case). NULL on every other kind of
-- item, and on a candidate that came without one, as all did before this.
--
-- Like the rest of the feed, nothing here is read by the trading path.
ALTER TABLE feed_items ADD COLUMN whole_case TEXT
    CHECK (whole_case IS NULL OR (kind = 'candidate' AND json_valid(whole_case) AND json_type(whole_case) = 'object'));
