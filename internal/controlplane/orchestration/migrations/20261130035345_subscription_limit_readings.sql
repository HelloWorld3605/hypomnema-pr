-- +goose Up
CREATE TABLE subscription_limit_readings (
    account_id   TEXT    NOT NULL,
    window_name  TEXT    NOT NULL,
    used_percent REAL    NOT NULL,
    resets_at    INTEGER,
    read_at      INTEGER NOT NULL
) STRICT;

CREATE INDEX subscription_limit_readings_account_window ON subscription_limit_readings(account_id, window_name, read_at);
CREATE INDEX subscription_limit_readings_age ON subscription_limit_readings(read_at);

-- +goose Down
DROP TABLE subscription_limit_readings;
