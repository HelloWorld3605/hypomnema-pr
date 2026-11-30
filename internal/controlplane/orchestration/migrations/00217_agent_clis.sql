-- +goose Up
-- The agent CLIs the control plane names for every node that keeps its own copies (issue #919,
-- internal/controlplane/agentclis). The fleet's switch is off: merging or releasing this turns nothing on; only
-- the owner does.
CREATE TABLE agent_cli_fleet (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    enabled    INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT;

INSERT INTO agent_cli_fleet (id, enabled, updated_at) VALUES (1, 0, 0);

-- One row a CLI: the owner's choice (a fixed version, or NULL for the latest), the count of a person's retries,
-- which only grows, and the last good lookup with the last try's time and error.
CREATE TABLE agent_clis (
    name          TEXT    PRIMARY KEY CHECK (name IN ('claude', 'codex', 'omp', 'opencode')),
    fixed_version TEXT,
    retry         INTEGER NOT NULL DEFAULT 0 CHECK (retry >= 0),
    latest        TEXT,
    looked_at     INTEGER,
    lookup_error  TEXT,
    updated_at    INTEGER NOT NULL
) STRICT;

INSERT INTO agent_clis (name, updated_at) VALUES ('claude', 0), ('codex', 0), ('omp', 0), ('opencode', 0);

-- Each release a lookup found, or this control plane's own pin: its files by system as JSON, and when a node
-- that keeps its own copies first used it, which a fixed version needs.
CREATE TABLE agent_cli_releases (
    cli       TEXT    NOT NULL REFERENCES agent_clis (name),
    version   TEXT    NOT NULL,
    files     TEXT    NOT NULL,
    found_at  INTEGER NOT NULL,
    passed_at INTEGER,
    PRIMARY KEY (cli, version)
) STRICT;

-- +goose Down
DROP TABLE agent_cli_releases;
DROP TABLE agent_clis;
DROP TABLE agent_cli_fleet;
