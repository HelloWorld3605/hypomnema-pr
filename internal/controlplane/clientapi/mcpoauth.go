package clientapi

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The pages of a remote MCP server's OAuth sign-in (issue #1772, decision 4), outside the contract as the GitHub
// App's are: Hypomnema's Client ID Metadata Document, which authorization servers fetch without a sign-in, and the
// callback the browser comes back to, a page of the owner's session as Coder's MCP callback is a page of its user's
// (coderd/mcp.go, mcpServerOAuth2Callback) and Onyx's attempt is its user's (backend/onyx/oauth/
// authorization_attempt.py:96-124).

// MCPOAuth is what the pages ask of the service that signs MCP servers in.
type MCPOAuth interface {
	MCPClientMetadata(callbackID string) (mcpclient.MetadataDocument, error)
	CompleteMCPCallback(ctx context.Context, callbackID string, query url.Values) (integration.Connection, error)
}

// registerMCPOAuthPages adds the sign-in's pages to mux: each at its shared address, and at a server's own under it
// (/{callback}), for an authorization server that does not send its issuer back (integration/mcpoauth.go).
func (s *Server) registerMCPOAuthPages(mux *http.ServeMux) {
	mux.HandleFunc("GET "+integration.MCPClientMetadataPath, s.mcpClientMetadata)
	mux.HandleFunc("GET "+integration.MCPClientMetadataPath+"/{callback}", s.mcpClientMetadata)
	mux.HandleFunc("GET "+integration.MCPCallbackPath, s.mcpCallback)
	mux.HandleFunc("GET "+integration.MCPCallbackPath+"/{callback}", s.mcpCallback)
}

// mcpClientMetadata serves the metadata document as JSON, cached an hour as Onyx serves its own
// (MCP_OAUTH_CLIENT_METADATA_CACHE_CONTROL, client_metadata.py:12).
func (s *Server) mcpClientMetadata(w http.ResponseWriter, r *http.Request) {
	oauth, ok := s.integrations.(MCPOAuth)
	if !ok {
		http.NotFound(w, r)

		return
	}

	doc, err := oauth.MCPClientMetadata(r.PathValue("callback"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_ = json.NewEncoder(w).Encode(doc) //nolint:errchkjson // The client left; there is no one to tell.
}

// mcpCallback takes the browser back from the authorization server: only the owner's session, or the owner's token,
// opens it. Its address holds the code, so it is not logged; the page says how the sign-in ended, in words that hold
// no secret.
func (s *Server) mcpCallback(w http.ResponseWriter, r *http.Request) {
	mcpPageHeaders(w)

	oauth, ok := s.integrations.(MCPOAuth)
	if !ok {
		http.Error(w, "this control plane signs no MCP server in", http.StatusServiceUnavailable)

		return
	}

	tok, _, err := s.authenticate(r.Context(), r)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		_ = mcpPage.Execute(w, mcpPageData{Problem: "Sign in to Hypomnema in this browser first, then open this " +
			"page again."})

		return
	}

	if tok.Kind != bearertoken.Owner {
		http.Error(w, "only the owner signs in to an MCP server", http.StatusForbidden)

		return
	}

	callback := r.PathValue("callback")
	if callback != "" && !mcpclient.ValidCallbackID(callback) {
		http.NotFound(w, r)

		return
	}

	conn, err := oauth.CompleteMCPCallback(r.Context(), callback, r.URL.Query())

	switch {
	case errors.Is(err, orchestration.ErrNotFound):
		w.WriteHeader(http.StatusBadRequest)
		_ = mcpPage.Execute(w, mcpPageData{Problem: err.Error()})
	case err != nil:
		s.logger.WarnContext(r.Context(), "an MCP sign-in did not complete", slog.String("event", "clientapi.mcp_oauth"),
			slog.String("error", err.Error()))
		w.WriteHeader(http.StatusBadRequest)
		_ = mcpPage.Execute(w, mcpPageData{Problem: err.Error()})
	default:
		data := mcpPageData{Label: conn.Label}
		if conn.MCP != nil {
			data.Issuer, data.State = conn.MCP.Issuer, conn.MCP.State
		}

		_ = mcpPage.Execute(w, data)
	}
}

// mcpPageHeaders keep the callback out of caches, frames and referrers: its address holds the code.
func mcpPageHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; "+
		"base-uri 'none'")
}

type mcpPageData struct {
	Problem string
	Label   string
	Issuer  string
	State   string
}

var mcpPage = template.Must(template.New("mcp-oauth").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>MCP sign-in · Hypomnema</title>
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:40rem;margin:2rem auto;padding:0 1rem;color:#1f2328}
.problem{background:#fff4e5;border:1px solid #f5c77e;padding:.6rem .8rem;border-radius:6px}</style></head><body>
<h1>MCP sign-in</h1>
{{if .Problem}}<p class="problem">{{.Problem}}</p>
{{else}}<p>Signed in{{with .Issuer}} at {{.}}{{end}}: <code>mcp:{{.Label}}</code> is
{{if eq .State "connected"}}connected{{else}}{{.State}}{{end}}. Every Bot and worker given this server uses this
sign-in. You can close this page.</p>{{end}}
</body></html>
`))
