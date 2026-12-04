-- MCP Apps (issue #1772, decision 19): a remote MCP server's tool that declares a ui:// page is shown to the owner
-- in the chat where a Bot called it, with that page, the call's arguments and its result. The chat gets one message
-- of kind 'mcp_app' for it, as an artifact's (00071). What is kept lives as long as the chat: a reload or a chat
-- opened again shows the app from here, and deleting the chat deletes it. A page is kept once by its SHA-256, as an
-- artifact's files are: a tool called again with the same page keeps only its new arguments and result.

-- +goose Up
CREATE TABLE mcp_app_pages (
    sha256 TEXT    NOT NULL PRIMARY KEY CHECK (length(sha256) = 64),
    size   INTEGER NOT NULL CHECK (size >= 0),
    html   TEXT    NOT NULL
) STRICT;

CREATE TABLE mcp_apps (
    id            TEXT    NOT NULL PRIMARY KEY,
    chat_id       TEXT    NOT NULL REFERENCES chats (id),
    -- The Bot whose call it was, as its chat's; an app's own calls are decided as that Bot's.
    bot_id        TEXT    NOT NULL,
    -- The chat's message of kind 'mcp_app' that shows it.
    message_seq   INTEGER NOT NULL,
    -- The Connection mcp:<label> the tool is of, the tool's own name and its title.
    label         TEXT    NOT NULL,
    tool          TEXT    NOT NULL,
    title         TEXT    NOT NULL,
    resource_uri  TEXT    NOT NULL CHECK (resource_uri LIKE 'ui://%'),
    page_sha256   TEXT    NOT NULL REFERENCES mcp_app_pages (sha256),
    -- The origins the page declared it needs, as JSON (mcpclient.AppCSP); its frame's policy is made from them.
    csp           TEXT    NOT NULL DEFAULT '{}',
    -- 1 or 0 when the page said whether it wants a border, NULL when it did not.
    prefers_border INTEGER CHECK (prefers_border IN (0, 1)),
    -- The call's arguments and the tool's result, as JSON, as the agent was answered.
    tool_input    TEXT    NOT NULL,
    tool_result   TEXT    NOT NULL,
    created_at    INTEGER NOT NULL
) STRICT;

CREATE INDEX mcp_apps_chat ON mcp_apps (chat_id);
CREATE UNIQUE INDEX mcp_apps_message ON mcp_apps (message_seq);
CREATE INDEX mcp_apps_page ON mcp_apps (page_sha256);

-- A chat message's kind takes 'mcp_app'. SQLite changes a CHECK only by rebuilding; the column alone is made again,
-- as 00071 and 00112 did, with the index whose condition names it dropped first and made again as 00237 made it.
DROP INDEX chat_messages_non_owner_turn;
ALTER TABLE chat_messages ADD COLUMN kind_new TEXT NOT NULL DEFAULT ''
    CHECK (kind_new IN ('', 'wake', 'failed', 'stopped', 'approval', 'artifact', 'continued', 'cut', 'mcp_app'));
UPDATE chat_messages SET kind_new = kind;
ALTER TABLE chat_messages DROP COLUMN kind;
ALTER TABLE chat_messages RENAME COLUMN kind_new TO kind;
CREATE INDEX chat_messages_non_owner_turn ON chat_messages (chat_id)
WHERE typeof(event_seq) = 'null'
  AND kind <> 'continued' AND kind <> 'approval'
  AND ((role = 'owner' AND sender_id IS NOT NULL)
       OR (role <> 'owner' AND to_coordinator = 1))
  AND (wake_by IS NULL OR (wake_by <> 'owner' AND wake_by <> 'bot_for_owner'));

-- +goose Down
DELETE FROM chat_messages WHERE kind = 'mcp_app';
DROP INDEX chat_messages_non_owner_turn;
ALTER TABLE chat_messages ADD COLUMN kind_old TEXT NOT NULL DEFAULT ''
    CHECK (kind_old IN ('', 'wake', 'failed', 'stopped', 'approval', 'artifact', 'continued', 'cut'));
UPDATE chat_messages SET kind_old = kind;
ALTER TABLE chat_messages DROP COLUMN kind;
ALTER TABLE chat_messages RENAME COLUMN kind_old TO kind;
CREATE INDEX chat_messages_non_owner_turn ON chat_messages (chat_id)
WHERE typeof(event_seq) = 'null'
  AND kind <> 'continued' AND kind <> 'approval'
  AND ((role = 'owner' AND sender_id IS NOT NULL)
       OR (role <> 'owner' AND to_coordinator = 1))
  AND (wake_by IS NULL OR (wake_by <> 'owner' AND wake_by <> 'bot_for_owner'));
DROP INDEX mcp_apps_page;
DROP INDEX mcp_apps_message;
DROP INDEX mcp_apps_chat;
DROP TABLE mcp_apps;
DROP TABLE mcp_app_pages;
