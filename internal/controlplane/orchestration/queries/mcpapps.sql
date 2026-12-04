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

-- name: DeleteMCPAppsOfChat :exec
DELETE FROM mcp_apps WHERE chat_id = @chat_id;

-- name: DeleteUnusedMCPAppPages :exec
-- The pages no kept app shows any more.
DELETE FROM mcp_app_pages
WHERE NOT EXISTS (SELECT 1 FROM mcp_apps a WHERE a.page_sha256 = mcp_app_pages.sha256);
