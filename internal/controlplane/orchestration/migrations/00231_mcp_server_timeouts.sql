-- The timeouts of a remote MCP server, a Connection of the Integration mcp (issue #1772, decision 8): how long a
-- connect with its tool listing may take, and how long one tool call, in milliseconds, as Coder bounds each server
-- (coderd/x/chatd/mcpclient/mcpclient.go:61-69) and Omnigent sets them per service. NULL is the default, 10 s and
-- 60 s. Every other Connection leaves them NULL.

-- +goose Up
ALTER TABLE connections ADD COLUMN connect_timeout_ms INTEGER;
ALTER TABLE connections ADD COLUMN call_timeout_ms INTEGER;

-- +goose Down
ALTER TABLE connections DROP COLUMN call_timeout_ms;
ALTER TABLE connections DROP COLUMN connect_timeout_ms;
