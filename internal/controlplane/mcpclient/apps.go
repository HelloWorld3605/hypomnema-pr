package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP Apps (issue #1772, decision 19; the extension io.modelcontextprotocol/ui, SEP-1865, read at
// modelcontextprotocol/ext-apps 87bcdc8: specification/2026-01-26/apps.mdx and specification/draft/apps.mdx). A tool
// that declares a ui:// resource in its _meta.ui.resourceUri is shown to the owner with that resource, an HTML page,
// beside its normal result; the page is read from the same server with the same credential as the tool's call.

const (
	// AppsExtensionID is the extension's identifier (apps.mdx "Extension Identifier").
	AppsExtensionID = "io.modelcontextprotocol/ui"
	// AppMIMEType is the one type of app resource there is (apps.mdx "Content Requirements").
	AppMIMEType = "text/html;profile=mcp-app"
	// MaxAppBytes bounds a page's HTML: OpenClaw's MCP_APP_RESOURCE_MAX_BYTES (src/agents/mcp-ui-resource.ts:20).
	MaxAppBytes = 2 << 20
	// maxAppResponseBytes bounds the HTTP answer that carries the page: JSON escaping may make each byte six, plus the
	// envelope, as maxContentResponseBytes allows for a resource.
	maxAppResponseBytes = 6*MaxAppBytes + 64<<10
	// maxAppDomains bounds each list of origins a page may declare, which is written into its frame's policy.
	maxAppDomains = 32
	// maxAppURI bounds a ui:// address, OpenClaw's (mcp-ui-resource.ts:205).
	maxAppURI = 2048
)

// Reasons an app is not shown. The tool's own result is never affected.
var (
	// ErrAppType: the resource is not of AppMIMEType (fast-agent aggregator_app_integrations.py:383-393 refuses it).
	ErrAppType = errors.New("the app's resource is not " + AppMIMEType)
	// ErrAppTooLarge: the page is larger than MaxAppBytes.
	ErrAppTooLarge = fmt.Errorf("the app's page is larger than %d bytes", MaxAppBytes)
	// ErrAppMissing: the server has no such resource, or gave not exactly one.
	ErrAppMissing = errors.New("the server gave no app resource at that address")
)

// Visibility values of a tool (apps.mdx "Visibility").
const (
	VisibleToModel = "model"
	VisibleToApp   = "app"
)

// ToolApp is the app a tool declares: the ui:// address of its page, and whom it is visible to (apps.mdx "Resource
// Discovery": _meta.ui.resourceUri, or the deprecated flat _meta["ui/resourceUri"]; visibility defaults to both).
// An address that is not ui:// is none, as fast-agent skips it (aggregator_app_integrations.py:242).
func ToolApp(t *mcp.Tool) (uri string, visibility []string) {
	visibility = []string{VisibleToModel, VisibleToApp}
	if t == nil || t.Meta == nil {
		return "", visibility
	}

	ui, _ := t.Meta["ui"].(map[string]any)

	uri, _ = ui["resourceUri"].(string)
	if uri == "" {
		uri, _ = t.Meta["ui/resourceUri"].(string)
	}

	if !strings.HasPrefix(uri, "ui://") || len(uri) > maxAppURI || !utf8.ValidString(uri) {
		uri = ""
	}

	if list, ok := ui["visibility"].([]any); ok {
		visibility = []string{}

		for _, v := range list {
			if s, ok := v.(string); ok && (s == VisibleToModel || s == VisibleToApp) && !slices.Contains(visibility, s) {
				visibility = append(visibility, s)
			}
		}
	}

	return uri, visibility
}

// AppCSP is the origins a page declares it needs (apps.mdx McpUiResourceCsp), each kept only when it is a plain
// https or wss origin, so that nothing else can be written into its frame's policy.
type AppCSP struct {
	ConnectDomains  []string `json:"connectDomains,omitempty"`
	ResourceDomains []string `json:"resourceDomains,omitempty"`
	FrameDomains    []string `json:"frameDomains,omitempty"`
	BaseURIDomains  []string `json:"baseUriDomains,omitempty"`
}

// App is an app's page as read from its server.
type App struct {
	URI  string
	HTML string
	CSP  AppCSP
	// PrefersBorder is the page's wish for a border, nil when it has none (apps.mdx UIResourceMeta).
	PrefersBorder *bool
}

// ReadApp reads a tool's app from the server: resources/read of its ui:// address (apps.mdx "Resource Discovery":
// the host MUST use resources/read), which must give one content of AppMIMEType, its HTML as text or base64, at
// most MaxAppBytes, as OpenClaw's fetchMcpAppView reads it (mcp-ui-resource.ts:315-334). What the page repeats of
// the headers sent is hidden, as a tool's result is. Its _meta.ui is the content's, else the resource listing's
// (draft apps.mdx "Metadata Location"; OpenClaw's resolveListingUiMeta, mcp-ui-resource.ts:247-270).
func (s *Session) ReadApp(ctx context.Context, uri string) (App, error) {
	if !strings.HasPrefix(uri, "ui://") || len(uri) > maxAppURI {
		return App{}, ErrAppMissing
	}

	ctx, cancel := context.WithTimeout(ctx, s.server.callTimeout())
	defer cancel()

	limit := &responseLimit{bytes: maxAppResponseBytes}

	res, err := s.cs.ReadResource(context.WithValue(ctx, responseLimitKey{}, limit), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		if limit.exceeded.Load() {
			return App{}, ErrAppTooLarge
		}

		// Not found is -32602 since SEP-2164 (go-sdk mcp/resource.go, ResourceNotFoundError), -32002 before it.
		var rpc *jsonrpc.Error
		if errors.As(err, &rpc) && (rpc.Code == jsonrpc.CodeInvalidParams || rpc.Code == -32002) {
			return App{}, ErrAppMissing
		}

		return App{}, s.auth.explain("reading the app "+uri, err)
	}

	if res == nil || len(res.Contents) != 1 || res.Contents[0] == nil {
		return App{}, ErrAppMissing
	}

	c := res.Contents[0]
	if c.URI != "" && c.URI != uri {
		return App{}, ErrAppMissing
	}

	if !IsAppType(c.MIMEType) {
		return App{}, ErrAppType
	}

	html := c.Text
	if c.Blob != nil {
		html = string(c.Blob)
	}

	if len(html) > MaxAppBytes {
		return App{}, ErrAppTooLarge
	}

	if !utf8.ValidString(html) {
		return App{}, errors.New("the app's page is not UTF-8 text")
	}

	ui, _ := c.Meta["ui"].(map[string]any)
	if ui == nil {
		ui = s.listedAppMeta(ctx, uri)
	}

	app := App{URI: uri, HTML: s.auth.redactor().hide(html), CSP: appCSP(ui)}
	if b, ok := ui["prefersBorder"].(bool); ok {
		app.PrefersBorder = &b
	}

	return app, nil
}

// listedAppMeta is the _meta.ui the server's resource listing gives the page, when it lists it; none when it does
// not or cannot be read, which is no failure: an app page may be left out of the listing (apps.mdx "Behavior").
func (s *Session) listedAppMeta(ctx context.Context, uri string) map[string]any {
	if s.capabilities().Resources == nil {
		return nil
	}

	limit := &responseLimit{bytes: maxContentResponseBytes}
	ctx = context.WithValue(ctx, responseLimitKey{}, limit)

	params := &mcp.ListResourcesParams{}

	for range maxTools {
		res, err := s.cs.ListResources(ctx, params)
		if err != nil || res == nil {
			return nil
		}

		for _, r := range res.Resources {
			if r != nil && r.URI == uri {
				ui, _ := r.Meta["ui"].(map[string]any)

				return ui
			}
		}

		if res.NextCursor == "" {
			return nil
		}

		params = &mcp.ListResourcesParams{Cursor: res.NextCursor}
	}

	return nil
}

// IsAppType says whether a resource's type is the app type: text/html with the parameter profile=mcp-app, the
// type and the parameter's name in any case, as LibreChat's isMcpAppMimeType reads it
// (packages/data-provider/src/mcp/appMime.ts).
func IsAppType(mimeType string) bool {
	t, params, err := mime.ParseMediaType(mimeType)

	return err == nil && t == "text/html" && params["profile"] == "mcp-app"
}

// appOrigin is an origin a page may name: https or wss, a host whose leftmost label may be *, and a port; no path,
// no quote, no space, nothing else a policy would read as more of itself (LibreChat's APP_LINK_HOST_PATTERN,
// client/src/utils/mcpApps.ts, and the reference host's sanitizeCspDomains, examples/basic-host/serve.ts:57-66).
var appOrigin = regexp.MustCompile(`^(https|wss)://(\*\.)?` + appLabel + `(\.` + appLabel + `)*(:[0-9]{1,5})?$`)

// appLabel is one label of a host name.
const appLabel = `[a-z0-9]([a-z0-9-]*[a-z0-9])?`

func appCSP(ui map[string]any) AppCSP {
	csp, _ := ui["csp"].(map[string]any)

	return AppCSP{
		ConnectDomains:  appDomains(csp["connectDomains"]),
		ResourceDomains: appDomains(csp["resourceDomains"]),
		FrameDomains:    appDomains(csp["frameDomains"]),
		BaseURIDomains:  appDomains(csp["baseUriDomains"]),
	}
}

func appDomains(v any) []string {
	list, _ := v.([]any)

	var out []string

	for _, item := range list {
		s, _ := item.(string)
		s = strings.ToLower(strings.TrimSuffix(s, "/"))

		if appOrigin.MatchString(s) && !slices.Contains(out, s) && len(out) < maxAppDomains {
			out = append(out, s)
		}
	}

	return out
}
