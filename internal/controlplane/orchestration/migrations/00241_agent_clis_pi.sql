-- pi, the coordinator's coding agent on the control plane's host, joins the fleet's agent CLIs (issue #1813).
--
-- SQLite cannot change a column's check in place: agent_clis and agent_cli_releases are rebuilt from 00236's
-- definitions with pi among the names, their rows kept aside and put back (after 00236_gateway_antigravity_agy.sql).

-- +goose Up
PRAGMA defer_foreign_keys = ON;

CREATE TABLE agent_clis_kept AS SELECT * FROM agent_clis;
CREATE TABLE agent_cli_releases_kept AS SELECT * FROM agent_cli_releases;

DROP TABLE agent_cli_releases;
DROP TABLE agent_clis;

CREATE TABLE agent_clis (
    name          TEXT    PRIMARY KEY CHECK (name IN ('claude', 'codex', 'omp', 'opencode', 'agy', 'pi')),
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
INSERT INTO agent_clis (name, updated_at) VALUES ('pi', 0);
INSERT INTO agent_cli_releases SELECT * FROM agent_cli_releases_kept;

DROP TABLE agent_cli_releases_kept;
DROP TABLE agent_clis_kept;

-- +goose Down
PRAGMA defer_foreign_keys = ON;

CREATE TABLE agent_clis_kept AS SELECT * FROM agent_clis WHERE name <> 'pi';
CREATE TABLE agent_cli_releases_kept AS SELECT * FROM agent_cli_releases WHERE cli <> 'pi';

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
INSERT INTO agent_cli_releases SELECT * FROM agent_cli_releases_kept;

DROP TABLE agent_cli_releases_kept;
DROP TABLE agent_clis_kept;
