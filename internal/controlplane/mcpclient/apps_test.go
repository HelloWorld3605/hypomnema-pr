package mcpclient

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
)

func TestIsAppTypeIsTheMCPAppProfileOfHTML(t *testing.T) {
	t.Parallel()

	for mime, want := range map[string]bool{
		"text/html;profile=mcp-app":   true,
		"TEXT/HTML; Profile=mcp-app":  true,
		"text/html; profile=mcp-app ": true,
		"text/html":                   false,
		"text/html;profile=other":     false,
		"application/json":            false,
		"":                            false,
	} {
		assert.Equal(t, want, IsAppType(mime), mime)
	}
}

func TestToolAppReadsOnlyAUIAddress(t *testing.T) {
	t.Parallel()

	both := []string{VisibleToModel, VisibleToApp}

	for name, c := range map[string]struct {
		meta       mcp.Meta
		uri        string
		visibility []string
	}{
		"none":       {nil, "", both},
		"nested":     {mcp.Meta{"ui": map[string]any{"resourceUri": "ui://a/b"}}, "ui://a/b", both},
		"deprecated": {mcp.Meta{"ui/resourceUri": "ui://a/b"}, "ui://a/b", both},
		"web":        {mcp.Meta{"ui": map[string]any{"resourceUri": "https://a.test/b"}}, "", both},
		"app only": {
			mcp.Meta{"ui": map[string]any{"resourceUri": "ui://a/b", "visibility": []any{"app", "app", "x"}}},
			"ui://a/b", []string{VisibleToApp},
		},
		"nobody": {mcp.Meta{"ui": map[string]any{"visibility": []any{}}}, "", []string{}},
	} {
		uri, visibility := ToolApp(&mcp.Tool{Name: "t", Meta: c.meta})
		assert.Equal(t, c.uri, uri, name)
		assert.Equal(t, c.visibility, visibility, name)
	}
}

func TestAppCSPKeepsOnlyPlainOrigins(t *testing.T) {
	t.Parallel()

	csp := appCSP(map[string]any{"csp": map[string]any{
		"connectDomains": []any{
			"https://api.example.test", "HTTPS://API.example.test/", "wss://*.example.test:8443",
			"http://plain.example.test", "https://a.test/path", "https://a.test; script-src *", "'self'", 7,
		},
		"frameDomains": "https://not-a-list.test",
	}})

	assert.Equal(t, []string{"https://api.example.test", "wss://*.example.test:8443"}, csp.ConnectDomains)
	assert.Empty(t, csp.FrameDomains)
}
