package orchestration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// MCP Apps (issue #1772, decision 19): the page a remote MCP server's tool declares (a ui:// resource of type
// text/html;profile=mcp-app), shown to the owner in the chat of the Bot that called the tool, with the call's
// arguments and result. The chat gets one message of kind mcp_app for it, as an artifact's (artifacts.go), and the
// app is kept as long as the chat: a reload or the chat opened again shows it from here (OpenClaw keeps a view ten
// minutes in memory, mcp-ui-resource.ts:21, which a chat read the next day would not find). The page is kept once by
// its SHA-256, as an artifact's files are.

// MCPAppIDPrefix starts every app's id.
const MCPAppIDPrefix = "app"

// MaxMCPAppBytes bounds what one app keeps, its page with the call's arguments and result: OpenClaw's
// MCP_APP_VIEW_MAX_BYTES (src/agents/mcp-ui-resource.ts:23).
const MaxMCPAppBytes = 6 << 20

// MaxMCPAppsPerChat and MaxMCPAppChatBytes bound how many apps and total bytes one chat may keep (issue #1994;
// OpenClaw caps 32 views / 64 MiB).
const (
	MaxMCPAppsPerChat  = 32
	MaxMCPAppChatBytes = 64 << 20
)

// maxMCPAppTitle bounds an app's title, as shown on its card.
const maxMCPAppTitle = 200

// MCPAppCard is what an mcp_app message shows: which server's tool the app is of.
type MCPAppCard struct {
	ID string
	// Label is the server's Connection, mcp:<Label>; Tool the tool's own name; Title what the card says.
	Label string
	Tool  string
	Title string
}

// MCPApp is a kept app with its page.
type MCPApp struct {
	MCPAppCard

	ChatID      string
	Bot         string
	MessageSeq  int64
	ResourceURI string
	HTML        string
	// CSP is the origins the page declared, as JSON (the integration's mcpclient.AppCSP).
	CSP           json.RawMessage
	PrefersBorder *bool
	// ToolInput is the call's arguments, a JSON object; ToolResult the tool's result as the agent was answered, an
	// MCP CallToolResult.
	ToolInput  json.RawMessage
	ToolResult json.RawMessage
	CreatedAt  time.Time
}

// NewMCPApp is an app to keep in a Bot's chat.
type NewMCPApp struct {
	ChatID, Bot        string
	Label, Tool, Title string
	ResourceURI        string
	HTML               string
	CSP                json.RawMessage
	PrefersBorder      *bool
	ToolInput          json.RawMessage
	ToolResult         json.RawMessage
}

// KeepMCPApp keeps an app in its Bot's chat with the message that shows it. An app larger than MaxMCPAppBytes, of
// a chat that is not the Bot's, or with arguments or a result that are not JSON is refused.
func (s *Service) KeepMCPApp(ctx context.Context, in NewMCPApp) (MCPApp, error) {
	if !strings.HasPrefix(in.ResourceURI, "ui://") {
		return MCPApp{}, fmt.Errorf("%w: an app's page is at a ui:// address", ErrInvalid)
	}

	if len(in.HTML)+len(in.ToolInput)+len(in.ToolResult) > MaxMCPAppBytes {
		return MCPApp{}, fmt.Errorf("%w: an app keeps at most %d bytes", ErrInvalid, MaxMCPAppBytes)
	}

	csp := in.CSP
	if len(csp) == 0 {
		csp = json.RawMessage(`{}`)
	}

	for _, raw := range []json.RawMessage{csp, in.ToolInput, in.ToolResult} {
		if !json.Valid(raw) {
			return MCPApp{}, fmt.Errorf("%w: an app's data is not JSON", ErrInvalid)
		}
	}

	title := clipAppTitle(strings.TrimSpace(in.Title))
	if title == "" {
		title = in.Tool
	}

	sum := sha256.Sum256([]byte(in.HTML))
	page := hex.EncodeToString(sum[:])
	id := s.newID(MCPAppIDPrefix)

	var border sql.NullInt64
	if in.PrefersBorder != nil {
		border.Valid = true
		if *in.PrefersBorder {
			border.Int64 = 1
		}
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		chat, err := q.GetChat(ctx, in.ChatID)
		if err != nil {
			return notFound(err, "chat", in.ChatID)
		}

		if chat.BotID != in.Bot {
			return fmt.Errorf("%w: chat %s is %s's, not %s's", ErrForbidden, in.ChatID, chat.BotID, in.Bot)
		}

		count, err := q.CountMCPAppsOfChat(ctx, in.ChatID)
		if err != nil {
			return fmt.Errorf("counting the chat's apps: %w", err)
		}

		if count >= MaxMCPAppsPerChat {
			return fmt.Errorf("%w: a chat keeps at most %d apps", ErrInvalid, MaxMCPAppsPerChat)
		}

		usedBytes, err := q.MCPAppBytesOfChat(ctx, in.ChatID)
		if err != nil {
			return fmt.Errorf("sizing the chat's apps: %w", err)
		}

		hasPage, err := q.ChatHasMCPAppPage(ctx, store.ChatHasMCPAppPageParams{
			ChatID: in.ChatID, PageSha256: page,
		})
		if err != nil {
			return fmt.Errorf("checking the chat's app pages: %w", err)
		}

		addedBytes := int64(len(in.ToolInput) + len(in.ToolResult))
		if !hasPage {
			addedBytes += int64(len(in.HTML))
		}

		if usedBytes+addedBytes > MaxMCPAppChatBytes {
			return fmt.Errorf("%w: a chat keeps at most %d bytes of apps", ErrInvalid, MaxMCPAppChatBytes)
		}

		seq, err := q.InsertChatMessage(ctx, store.InsertChatMessageParams{
			ChatID: in.ChatID, Role: string(ChatSystem), Kind: string(ChatMCPApp), Text: title, Now: now,
		})
		if err != nil {
			return fmt.Errorf("adding the app's message: %w", err)
		}

		if err := q.InsertMCPAppPage(ctx, store.InsertMCPAppPageParams{
			Sha256: page, Size: int64(len(in.HTML)), Html: in.HTML,
		}); err != nil {
			return fmt.Errorf("keeping the app's page: %w", err)
		}

		if err := q.InsertMCPApp(ctx, store.InsertMCPAppParams{
			ID: id, ChatID: in.ChatID, BotID: in.Bot, MessageSeq: seq, Label: in.Label, Tool: in.Tool, Title: title,
			ResourceUri: in.ResourceURI, PageSha256: page, Csp: string(csp), PrefersBorder: border,
			ToolInput: string(in.ToolInput), ToolResult: string(in.ToolResult), Now: now,
		}); err != nil {
			return fmt.Errorf("keeping the app: %w", err)
		}

		return q.TouchChat(ctx, store.TouchChatParams{ID: in.ChatID, Now: now})
	})
	if err != nil {
		return MCPApp{}, fmt.Errorf("keeping an app: %w", err)
	}

	return s.GetMCPApp(ctx, id)
}

// GetMCPApp returns a kept app with its page.
func (s *Service) GetMCPApp(ctx context.Context, id string) (MCPApp, error) {
	row, err := s.read().GetMCPApp(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPApp{}, fmt.Errorf("%w: app %s", ErrNotFound, id)
	}

	if err != nil {
		return MCPApp{}, fmt.Errorf("reading app %s: %w", id, err)
	}

	a := row.McpApp
	out := MCPApp{
		MCPAppCard: MCPAppCard{ID: a.ID, Label: a.Label, Tool: a.Tool, Title: a.Title},
		ChatID:     a.ChatID, Bot: a.BotID, MessageSeq: a.MessageSeq, ResourceURI: a.ResourceUri, HTML: row.Html,
		CSP: json.RawMessage(a.Csp), ToolInput: json.RawMessage(a.ToolInput),
		ToolResult: json.RawMessage(a.ToolResult), CreatedAt: millis(a.CreatedAt),
	}

	if a.PrefersBorder.Valid {
		b := a.PrefersBorder.Int64 == 1
		out.PrefersBorder = &b
	}

	return out, nil
}

// clipAppTitle cuts a title to maxMCPAppTitle bytes on a character boundary.
func clipAppTitle(s string) string {
	if len(s) <= maxMCPAppTitle {
		return s
	}

	cut := maxMCPAppTitle
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut]
}
