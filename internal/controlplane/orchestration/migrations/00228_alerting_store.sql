-- The alerting store (issue #1757, part 1): what the alerting layer found, what a source read and stored for its
-- next reads, and how each source is set. Written only through orchestration/alertingstore; no logic decides here.
--
-- alerting_findings: one row per episode of a condition, keyed by its fingerprint (source, subject, rule), as
-- Versus's vs_detection_episodes (pkg/storage/migrations/013_detection_episodes.sql): at most one open row per
-- fingerprint, held by a partial unique index; a resolved row stays as history and a new episode is a new row.
-- Its times follow Grafana's alert state (pkg/services/ngalert/state/state.go: StartsAt, EndsAt, LastSentAt), the
-- last notice's severity Versus's highest_notified_severity. Severities are Versus's (critical, warning, info).
-- labels is a JSON object of strings, blocks a JSON array of Robusta-like blocks (text, table, link, file).
--
-- alerting_costs: a cost source's stored answer, by day and service, so a later read reuses it rather than paying
-- for it again (decision 6, after Komiser's cached Cost Explorer reads); stale marks the rows a failed read could not
-- refresh, as "missing is never zero" (decision 8, Versus's FinOps design). A day is an ISO date in UTC, as Cost
-- Explorer's TimePeriod.
--
-- alerting_sources: each source's settings and counters: on or off, the Connection it reads ("aws:main-read"), the
-- Bot it wakes, the paid requests of one day (decision 6's cap), the last wake-up (decision 10's rate limit) and the
-- last read, the `since` of the next one (Versus's SignalSource.Pull cursor).

-- +goose Up
CREATE TABLE alerting_findings (
    id                TEXT    NOT NULL PRIMARY KEY,
    source            TEXT    NOT NULL CHECK (length(source) > 0),
    subject           TEXT    NOT NULL CHECK (length(subject) > 0),
    rule              TEXT    NOT NULL CHECK (length(rule) > 0),
    title             TEXT    NOT NULL,
    severity          TEXT    NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    labels            TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(labels) AND json_type(labels) = 'object'),
    blocks            TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(blocks) AND json_type(blocks) = 'array'),
    state             TEXT    NOT NULL CHECK (state IN ('pending', 'firing', 'recovering', 'resolved')),
    -- When the condition was first seen, when it was last seen, and when the episode ended (resolved only).
    starts_at         INTEGER NOT NULL,
    last_seen_at      INTEGER NOT NULL,
    ends_at           INTEGER,
    state_changed_at  INTEGER NOT NULL,
    -- The last notice sent about the finding: when, and at what severity; both or neither.
    notified_at       INTEGER,
    notified_severity TEXT CHECK (notified_severity IN ('info', 'warning', 'critical')),
    CHECK ((state = 'resolved') = (ends_at IS NOT NULL)),
    CHECK ((notified_at IS NULL) = (notified_severity IS NULL))
) STRICT;

CREATE UNIQUE INDEX alerting_findings_open ON alerting_findings (source, subject, rule) WHERE state <> 'resolved';
CREATE INDEX alerting_findings_recent ON alerting_findings (starts_at DESC, id DESC);

CREATE TABLE alerting_costs (
    source  TEXT    NOT NULL CHECK (length(source) > 0),
    day     TEXT    NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    service TEXT    NOT NULL CHECK (length(service) > 0),
    amount  REAL    NOT NULL,
    unit    TEXT    NOT NULL CHECK (length(unit) > 0),
    read_at INTEGER NOT NULL,
    stale   INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0, 1)),
    PRIMARY KEY (source, day, service)
) STRICT;

CREATE TABLE alerting_sources (
    name              TEXT    NOT NULL PRIMARY KEY CHECK (length(name) > 0),
    enabled           INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    connection        TEXT    NOT NULL DEFAULT '',
    bot_id            TEXT    REFERENCES bots (id) ON DELETE SET NULL,
    -- The paid requests made on paid_day (an ISO date in UTC); a request on another day starts the count again.
    paid_requests     INTEGER NOT NULL DEFAULT 0 CHECK (paid_requests >= 0),
    paid_day          TEXT    NOT NULL DEFAULT '',
    last_woke_at      INTEGER,
    last_collected_at INTEGER,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE alerting_sources;
DROP TABLE alerting_costs;
DROP INDEX alerting_findings_recent;
DROP INDEX alerting_findings_open;
DROP TABLE alerting_findings;
