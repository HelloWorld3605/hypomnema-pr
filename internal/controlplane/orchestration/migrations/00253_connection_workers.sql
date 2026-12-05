-- The workers switch of a remote MCP server (issue #1772, PR 9; owner, 2026-12-04). A Connection of kind mcp whose
-- switch is on is given to every Dispatch's worker with the Connections of its Run, when the Dispatch's offer is made,
-- as Claude Code and Codex give their user-level MCP servers to every session (`mcpServers`, `mcp_servers`), OpenClaw
-- its global MCP servers to every agent and Coder its deployment-wide MCP servers to every workspace chat. Off until
-- the owner turns it on, as the switch for chats is; no other kind of Connection has it.

-- +goose Up
ALTER TABLE connections ADD COLUMN workers INTEGER NOT NULL DEFAULT 0 CHECK (workers IN (0, 1));

-- +goose Down
ALTER TABLE connections DROP COLUMN workers;
