-- One row with the visit count. Each pod adds its own visits once per FLUSH_INTERVAL.
CREATE TABLE visits (
    id    integer PRIMARY KEY CHECK (id = 1),
    count bigint  NOT NULL DEFAULT 0 CHECK (count >= 0)
);
INSERT INTO visits (id, count) VALUES (1, 0);
