package cloudcode_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/cloudcode"
)

// Scenario (issue #1841, from OmniRoute's isGoogleVerificationUrl): only an official Google verification or appeal
// page is taken; a link on any other host, another scheme or another docs page is dropped, and an escaped slash is
// normalized.
func TestOnlyAnOfficialGoogleLinkIsTaken(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{
			raw:  "https://accounts.google.com/signin/continue?plt=1",
			want: "https://accounts.google.com/signin/continue?plt=1",
			ok:   true,
		},
		{raw: "https://forms.gle/appeal", want: "https://forms.gle/appeal", ok: true},
		{
			raw:  "https://docs.google.com/forms/d/e/1/viewform",
			want: "https://docs.google.com/forms/d/e/1/viewform",
			ok:   true,
		},
		{
			raw:  `https:\/\/accounts.google.com\/signin\/continue`,
			want: "https://accounts.google.com/signin/continue",
			ok:   true,
		},
		{raw: "https://support.google.com/appeal"},
		{raw: "https://docs.google.com/document/d/1"},
		{raw: "http://accounts.google.com/signin"},
		{raw: "javascript:alert(1)"},
		{raw: ""},
	} {
		got, ok := cloudcode.VerificationURL(tc.raw)
		assert.Equal(t, tc.ok, ok, tc.raw)
		assert.Equal(t, tc.want, got, tc.raw)
	}
}

// Scenario (issue #1841, ported from OmniRoute's antigravityHeaderScrub.ts): a request built for Google carries
// none of the headers a native Antigravity client never sends, while its own Authorization, Content-Type and
// User-Agent stay.
func TestTheHeadersANativeClientNeverSendsAreRemoved(t *testing.T) {
	t.Parallel()

	header := http.Header{
		"Authorization":           {"Bearer token"},
		"Content-Type":            {"application/json"},
		"User-Agent":              {"antigravity/ide/2.5.5"},
		"X-Forwarded-For":         {"10.0.0.1"},
		"X-Real-Ip":               {"10.0.0.1"},
		"Via":                     {"proxy"},
		"X-Stainless-Lang":        {"js"},
		"Sec-Ch-Ua":               {`"Chromium"`},
		"Sec-Fetch-Mode":          {"cors"},
		"Accept-Encoding":         {"gzip, deflate, br, zstd"},
		"X-Hypomnema-Internal":    {"1"},
		"X-Goog-User-Project":     {"bright-wave-1234"},
		"X-Forwarded-Proto":       {"https"},
		"X-Stainless-Retry-Count": {"1"},
	}

	cloudcode.ScrubHeaders(header)

	assert.Equal(t, "Bearer token", header.Get("Authorization"))
	assert.Equal(t, "application/json", header.Get("Content-Type"))
	assert.Equal(t, "antigravity/ide/2.5.5", header.Get("User-Agent"))
	assert.Equal(t, "bright-wave-1234", header.Get("X-Goog-User-Project"))

	for _, name := range []string{
		"X-Forwarded-For", "X-Real-Ip", "Via", "X-Stainless-Lang", "Sec-Ch-Ua", "Sec-Fetch-Mode",
		"Accept-Encoding", "X-Hypomnema-Internal", "X-Forwarded-Proto", "X-Stainless-Retry-Count",
	} {
		assert.Empty(t, header.Values(name), name)
	}
}
