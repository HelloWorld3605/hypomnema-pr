package cloudcode

import (
	"net/http"
	"strings"
)

// Headers no native Antigravity client sends to Google (issue #1841). A real
// Antigravity is a Node app: it sends no proxy tracing headers, no Stainless
// SDK headers and no Chromium Sec-* ones, and sending any of them reveals the
// request went through a third-party proxy. OmniRoute removes exactly these
// before Google (open-sse/services/antigravityHeaderScrub.ts, based on
// CLIProxyAPI's ScrubProxyAndFingerprintHeaders, internal/misc/header_utils.go).
var scrubbedHeaders = []string{
	// Proxy tracing.
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Real-Ip",
	"Forwarded", "Via",
	// Client identity (the Stainless SDK, Claude Code's, not Antigravity's).
	"X-Title", "X-Stainless-Lang", "X-Stainless-Package-Version", "X-Stainless-Os", "X-Stainless-Arch",
	"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout", "X-Stainless-Retry-Count",
	"X-Stainless-Helper-Method", "Http-Referer", "Referer",
	// Browser / Chromium fingerprint (Electron clients, not a Node app).
	"Sec-Ch-Ua", "Sec-Ch-Ua-Mobile", "Sec-Ch-Ua-Platform", "Sec-Fetch-Mode", "Sec-Fetch-Site",
	"Sec-Fetch-Dest", "Priority",
	// Encoding: the reference rewrites this to the Node client's "gzip, deflate, br". Go's transport cannot
	// decode br, so it is removed and Go's own "gzip" is sent instead, which a Node app may also send.
	"Accept-Encoding",
}

// ScrubHeaders removes what a native Antigravity client never sends. It is
// applied to every request built for Google, so an added egress header or a
// caller's header cannot ride along.
func ScrubHeaders(header http.Header) {
	for _, name := range scrubbedHeaders {
		header.Del(name)
	}

	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "x-hypomnema-") {
			header.Del(name)
		}
	}
}
