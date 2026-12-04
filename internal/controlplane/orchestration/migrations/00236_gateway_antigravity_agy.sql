-- Antigravity through the official agy CLI on nodes (issue #1867).
--
-- One mode per Antigravity provider: agy (its turns run on the owner's nodes with `agy acp`) or direct (the control
-- plane calls Google's Cloud Code API with the account's token, as before). A provider without a row runs agy, the
-- owner's default (owner, 2026-12-04). Both modes use the same accounts and their OAuth rows, so switching needs no
-- new sign-in (9router-go keeps its agy-acp provider apart from the antigravity one and reads the token of the
-- antigravity connection, internal/handlers/chat/agy_acp_credentials.go). The switch per provider follows the egress
-- pool's (00235).
--
-- agy joins the agent CLIs the control plane names for the nodes that keep their own copies (issue #919). SQLite
-- cannot change a column's check in place: agent_clis and agent_cli_releases are rebuilt from 00217's definitions
-- with agy among the names, their rows kept aside and put back.

-- +goose Up
CREATE TABLE gateway_antigravity_modes (
    provider   TEXT    NOT NULL PRIMARY KEY REFERENCES providers (name) ON DELETE CASCADE,
    mode       TEXT    NOT NULL CHECK (mode IN ('agy', 'direct')),
    updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

PRAGMA defer_foreign_keys = ON;

CREATE TABLE agent_clis_kept AS SELECT * FROM agent_clis;
CREATE TABLE agent_cli_releases_kept AS SELECT * FROM agent_cli_releases;

DROP TABLE agent_cli_releases;
DROP TABLE agent_clis;

CREATE TABLE agent_clis (
    name          TEXT    PRIMARY KEY CHECK (name IN ('claude', 'codex', 'omp', 'opencode', 'agy')),
    fixed_version TEXT,
    retry         INTEGER NOT NULL DEFAULT 0 CHECK (retry >= 0),
    latest        TEXT,
    looked_at     INTEGER,
    lookup_error  TEXT,
    updated_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_cli_releases (
    cli       TEXT    NOT NULL REFERENCES agent_clis (name),
    version   TEXT    NOT NULL,
    files     TEXT    NOT NULL,
    found_at  INTEGER NOT NULL,
    passed_at INTEGER,
    PRIMARY KEY (cli, version)
) STRICT;

INSERT INTO agent_clis SELECT * FROM agent_clis_kept;
INSERT INTO agent_clis (name, updated_at) VALUES ('agy', 0);
INSERT INTO agent_cli_releases SELECT * FROM agent_cli_releases_kept;

DROP TABLE agent_cli_releases_kept;
DROP TABLE agent_clis_kept;

-- +goose Down
PRAGMA defer_foreign_keys = ON;

CREATE TABLE agent_clis_kept AS SELECT * FROM agent_clis WHERE name <> 'agy';
CREATE TABLE agent_cli_releases_kept AS SELECT * FROM agent_cli_releases WHERE cli <> 'agy';

DROP TABLE agent_cli_releases;
DROP TABLE agent_clis;

CREATE TABLE agent_clis (
    name          TEXT    PRIMARY KEY CHECK (name IN ('claude', 'codex', 'omp', 'opencode')),
    fixed_version TEXT,
    retry         INTEGER NOT NULL DEFAULT 0 CHECK (retry >= 0),
    latest        TEXT,
    looked_at     INTEGER,
    lookup_error  TEXT,
    updated_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_cli_releases (
    cli       TEXT    NOT NULL REFERENCES agent_clis (name),
    version   TEXT    NOT NULL,
    files     TEXT    NOT NULL,
    found_at  INTEGER NOT NULL,
    passed_at INTEGER,
    PRIMARY KEY (cli, version)
) STRICT;

INSERT INTO agent_clis SELECT * FROM agent_clis_kept;
INSERT INTO agent_cli_releases SELECT * FROM agent_cli_releases_kept;

DROP TABLE agent_cli_releases_kept;
DROP TABLE agent_clis_kept;

DROP TABLE gateway_antigravity_modes;
