-- listening_readings, the items real searches read each UTC day, kept 7 days, fed only a source's "items this week"
-- (00195). No reference counts a week and no decision used the count, so it is removed with its table (issue #1382).

-- +goose Up
DROP TABLE listening_readings;

-- +goose Down
-- As 00195 made it; the counts are gone, and a source with none showed 0.
CREATE TABLE listening_readings (
    source      TEXT    NOT NULL CHECK (length(source) > 0),
    -- The UTC day, as YYYY-MM-DD.
    day         TEXT    NOT NULL CHECK (length(day) = 10),
    -- Items the day's real searches read, before duplicates are removed; a live test's are not counted.
    items       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (source, day)
) STRICT;
