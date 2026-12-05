package profilestore

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Compatible provider API types (From: 9router-go provider_nodes_write.go, OmniRoute AddCompatibleProviderModal.tsx).
const (
	APITypeChat      = "chat"
	APITypeResponses = "responses"
)

// MaxCustomHeaders bounds per-provider outbound header overrides (From: 9router-go provider_overrides.go).
const MaxCustomHeaders = 20

// BlockedCustomHeaders are gateway-owned and hop-by-hop headers that a provider's custom_headers may never set
// (From: 9router-go provider_overrides.go, OmniRoute open-sse/executors/default/customHeaders.ts).
var BlockedCustomHeaders = []string{
	"authorization",
	"host",
	"content-length",
	"content-type",
	"connection",
	"transfer-encoding",
	"cookie",
}

// IsBlockedCustomHeader reports whether name is a gateway-owned or hop-by-hop header (case-insensitive).
func IsBlockedCustomHeader(name string) bool {
	return slices.Contains(BlockedCustomHeaders, strings.ToLower(strings.TrimSpace(name)))
}

// ValidateCustomHeaders checks a compatible provider's custom_headers map: bounded count, valid header names,
// no CR/LF/NUL injection, no case-insensitive duplicates, and none of BlockedCustomHeaders.
func ValidateCustomHeaders(headers map[string]string) error {
	if len(headers) > MaxCustomHeaders {
		return fmt.Errorf("%w: custom_headers may contain at most %d entries", storeerr.ErrInvalid, MaxCustomHeaders)
	}

	seen := make(map[string]bool, len(headers))

	for k, v := range headers {
		if hasControlChars(k) || hasControlChars(v) {
			return fmt.Errorf("%w: custom_headers must not contain CR, LF, or NUL characters", storeerr.ErrInvalid)
		}

		trimmed := strings.TrimSpace(k)
		if trimmed == "" || !isValidHeaderName(trimmed) {
			return fmt.Errorf("%w: custom_headers contains an invalid header name %q", storeerr.ErrInvalid, k)
		}

		lower := strings.ToLower(trimmed)
		if IsBlockedCustomHeader(lower) {
			return fmt.Errorf("%w: custom_headers may not override %q", storeerr.ErrInvalid, trimmed)
		}

		if seen[lower] {
			return fmt.Errorf("%w: custom_headers lists %q more than once", storeerr.ErrInvalid, trimmed)
		}

		seen[lower] = true
	}

	return nil
}

// SanitizeCustomHeaders returns a safe copy of headers with blocked, malformed, or control-char entries dropped
// (defense-in-depth at request send time; From: OmniRoute customHeaders.ts).
func SanitizeCustomHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}

	out := make(map[string]string, len(headers))

	for k, v := range headers {
		if hasControlChars(k) || hasControlChars(v) {
			continue
		}

		trimmed := strings.TrimSpace(k)
		if trimmed == "" || !isValidHeaderName(trimmed) || IsBlockedCustomHeader(trimmed) {
			continue
		}

		out[trimmed] = strings.TrimSpace(v)
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

func hasControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

// isValidHeaderName checks RFC 7230 token characters for HTTP header field names.
func isValidHeaderName(name string) bool {
	for i := range len(name) {
		c := name[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		isToken := strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0

		if !isAlpha && !isDigit && !isToken {
			return false
		}
	}

	return true
}

// NormalizeCompatibleBaseURL strips trailing slashes and known lane suffixes so a compatible provider's base_url
// stores a clean prefix without double /v1/v1 (From: 9router-go provider_nodes_write.go, OmniRoute route.ts).
func NormalizeCompatibleBaseURL(kind, rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if trimmed == "" {
		return ""
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}

	path := strings.TrimRight(parsed.Path, "/")
	lowerPath := strings.ToLower(path)

	switch kind {
	case ProviderAnthropicCompatible:
		if strings.HasSuffix(lowerPath, "/messages") {
			path = path[:len(path)-len("/messages")]
			parsed.RawQuery = ""
		}
	case ProviderOpenAICompatible:
		switch {
		case strings.HasSuffix(lowerPath, "/chat/completions"):
			path = path[:len(path)-len("/chat/completions")]
			parsed.RawQuery = ""
		case strings.HasSuffix(lowerPath, "/responses"):
			path = path[:len(path)-len("/responses")]
			parsed.RawQuery = ""
		}
	}

	path = strings.TrimRight(path, "/")
	for strings.HasSuffix(strings.ToLower(path), "/v1/v1") {
		path = path[:len(path)-len("/v1")]
	}

	parsed.Path = path

	return strings.TrimRight(parsed.String(), "/")
}

// CompatibleLaneURL returns the full upstream endpoint URL for a compatible provider's inference lane
// (From: 9router-go CompatibleNodeLaneURL in internal/handlers/chat/connections_node.go).
func CompatibleLaneURL(kind, apiType, rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if trimmed == "" {
		return ""
	}

	lane := "/chat/completions"

	switch kind {
	case ProviderAnthropicCompatible:
		lane = "/messages"
	case ProviderOpenAICompatible:
		if apiType == APITypeResponses {
			lane = "/responses"
		}
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed + lane
	}

	path := strings.TrimRight(parsed.Path, "/")
	lowerPath := strings.ToLower(path)

	// If the caller already gave a full lane URL, leave it untouched.
	for _, known := range []string{"/chat/completions", "/responses", "/messages"} {
		if strings.HasSuffix(lowerPath, known) {
			parsed.Path = path

			return parsed.String()
		}
	}

	for strings.HasSuffix(strings.ToLower(path), "/v1/v1") {
		path = path[:len(path)-len("/v1")]
	}

	if path == "" {
		parsed.Path = "/v1" + lane
	} else {
		parsed.Path = path + lane
	}

	return parsed.String()
}

// CompatibleModelsURL returns the upstream /models discovery URL for a compatible provider.
func CompatibleModelsURL(kind, rawURL string) string {
	base := NormalizeCompatibleBaseURL(kind, rawURL)
	if base == "" {
		return ""
	}

	parsed, err := url.Parse(base)
	if err != nil {
		return base + "/models"
	}

	path := strings.TrimRight(parsed.Path, "/")
	if path == "" {
		parsed.Path = "/v1/models"
	} else {
		parsed.Path = path + "/models"
	}

	return parsed.String()
}

// IsOfficialAnthropicBaseURL reports whether rawURL targets Anthropic's official API host
// (From: OmniRoute open-sse/executors/default.ts isOfficialAnthropicBaseUrl).
func IsOfficialAnthropicBaseURL(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}

	return strings.EqualFold(parsed.Hostname(), "api.anthropic.com")
}

// SSRF IP ranges (From: internal/controlplane/browser/egress/policy.go, 9router-go IsCloudMetadataURL).
var (
	metadataPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.169.254/32"),
		netip.MustParsePrefix("169.254.170.2/32"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("fd00:ec2::254/128"),
	}
	linkLocalPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fe80::/10"),
	}
	privatePrefixes = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("fc00::/7"),
	}
	metadataHosts = []string{
		"metadata.google.internal",
		"metadata.goog",
		"metadata.azure.internal",
		"instance-data",
	}
)

func addrInPrefixes(addr netip.Addr, list []netip.Prefix) bool {
	for _, p := range list {
		if p.Contains(addr) {
			return true
		}
	}

	return false
}

// CheckBlockedIP rejects cloud metadata and link-local addresses always, and private/loopback/LAN addresses
// when allowPrivate is false.
func CheckBlockedIP(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid IP address", storeerr.ErrInvalid)
	}

	addr = addr.WithZone("").Unmap()

	if addrInPrefixes(addr, metadataPrefixes) {
		return fmt.Errorf("%w: cloud metadata address %s is blocked", storeerr.ErrInvalid, addr)
	}

	if addrInPrefixes(addr, linkLocalPrefixes) {
		return fmt.Errorf("%w: link-local address %s is blocked", storeerr.ErrInvalid, addr)
	}

	if !allowPrivate && addrInPrefixes(addr, privatePrefixes) {
		return fmt.Errorf("%w: private or loopback address %s is blocked", storeerr.ErrInvalid, addr)
	}

	return nil
}

// CheckCloudMetadataURL rejects URLs targeting cloud metadata endpoints or link-local IPs.
func CheckCloudMetadataURL(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return nil
	}

	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("%w: invalid base_url: %w", storeerr.ErrInvalid, err)
	}

	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if slices.Contains(metadataHosts, host) {
		return fmt.Errorf("%w: cloud metadata host %q is blocked", storeerr.ErrInvalid, host)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if err := CheckBlockedIP(addr, true); err != nil {
			return err
		}
	}

	return nil
}

// ValidateProviderURL checks a provider base_url against SSRF rules: scheme must be http/https with a host,
// cloud metadata/link-local are always blocked, and private/LAN/loopback hosts are blocked unless allowPrivate is true.
func ValidateProviderURL(rawURL string, allowPrivate bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w: invalid base_url: %w", storeerr.ErrInvalid, err)
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("%w: base_url is an http or https URL", storeerr.ErrInvalid)
	}

	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("%w: base_url must include a host", storeerr.ErrInvalid)
	}

	if err := CheckCloudMetadataURL(trimmed); err != nil {
		return err
	}

	if !allowPrivate && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return fmt.Errorf("%w: loopback host %q is blocked", storeerr.ErrInvalid, host)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		return CheckBlockedIP(addr, allowPrivate)
	}

	return nil
}

// ValidateProviderURLWithLookup validates rawURL and also resolves non-IP hostnames to block DNS rebinding
// to metadata or private addresses.
func ValidateProviderURLWithLookup(
	ctx context.Context,
	rawURL string,
	allowPrivate bool,
	lookup func(context.Context, string) ([]netip.Addr, error),
) error {
	if err := ValidateProviderURL(rawURL, allowPrivate); err != nil {
		return err
	}

	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w: invalid base_url: %w", storeerr.ErrInvalid, err)
	}

	host := strings.TrimSuffix(parsed.Hostname(), ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}

	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}

	addrs, err := lookup(ctx, host)
	if err != nil {
		// Let the actual HTTP dialer report DNS errors with a friendly message if lookup fails,
		// unless it's a context cancellation.
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return nil
	}

	for _, addr := range addrs {
		if err := CheckBlockedIP(addr, allowPrivate); err != nil {
			return err
		}
	}

	return nil
}
