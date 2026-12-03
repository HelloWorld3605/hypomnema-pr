-- Which tools of a remote MCP server agents are given (issue #1772, decision 9): the names of its tools to include,
-- or to exclude, each a JSON array, as Coder keeps a server's tool allow and deny lists
-- (coderd/x/chatd/mcpclient/mcpclient.go, ToolAllowList and ToolDenyList). NULL is none: every tool. Every other
-- Connection leaves them NULL.

-- +goose Up
ALTER TABLE connections ADD COLUMN tools_include TEXT;
ALTER TABLE connections ADD COLUMN tools_exclude TEXT;

-- +goose Down
ALTER TABLE connections DROP COLUMN tools_exclude;
ALTER TABLE connections DROP COLUMN tools_include;
