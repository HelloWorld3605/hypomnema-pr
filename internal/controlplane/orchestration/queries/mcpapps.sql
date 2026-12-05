-- name: InsertMCPAppPage :exec
-- An app's page, kept once by its SHA-256 (issue #1772, decision 19).
INSERT INTO mcp_app_pages (sha256, size, html) VALUES (@sha256, @size, @html)
ON CONFLICT (sha256) DO NOTHING;

-- name: InsertMCPApp :exec
INSERT INTO mcp_apps (id, chat_id, bot_id, message_seq, label, tool, title, resource_uri, page_sha256, csp,
                      prefers_border, tool_input, tool_result, created_at)
VALUES (@id, @chat_id, @bot_id, @message_seq, @label, @tool, @title, @resource_uri, @page_sha256, @csp,
        @prefers_border, @tool_input, @tool_result, @now);

-- name: GetMCPApp :one
SELECT sqlc.embed(mcp_apps), p.html
FROM mcp_apps JOIN mcp_app_pages p ON p.sha256 = mcp_apps.page_sha256
WHERE mcp_apps.id = @id;

-- name: CountMCPAppsOfChat :one
SELECT COUNT(*) FROM mcp_apps WHERE chat_id = @chat_id;

-- name: MCPAppBytesOfChat :one
-- Total bytes kept for a chat's apps: each app's tool input and result plus the unique pages referenced by the chat.
SELECT CAST(
    COALESCE((SELECT SUM(LENGTH(CAST(a.tool_input AS BLOB)) + LENGTH(CAST(a.tool_result AS BLOB))) FROM mcp_apps a WHERE a.chat_id = @chat_id), 0) +
    COALESCE((SELECT SUM(p.size) FROM mcp_app_pages p WHERE p.sha256 IN (SELECT DISTINCT a.page_sha256 FROM mcp_apps a WHERE a.chat_id = @chat_id)), 0)
AS INTEGER) AS total_bytes;

-- name: ChatHasMCPAppPage :one
SELECT EXISTS(SELECT 1 FROM mcp_apps WHERE chat_id = @chat_id AND page_sha256 = @page_sha256) AS has_page;

-- name: DeleteMCPAppsOfChat :exec
DELETE FROM mcp_apps WHERE chat_id = @chat_id;

-- name: DeleteUnusedMCPAppPages :exec
-- The pages no kept app shows any more.
DELETE FROM mcp_app_pages
WHERE NOT EXISTS (SELECT 1 FROM mcp_apps a WHERE a.page_sha256 = mcp_app_pages.sha256);
