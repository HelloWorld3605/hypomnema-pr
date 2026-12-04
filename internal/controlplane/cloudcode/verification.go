package cloudcode

import (
	"net/url"
	"strings"
)

// The links Google gives when it wants an Antigravity account verified or its
// terms suspension appealed (issue #1841). Only an official Google page is
// taken: the error body is untrusted, and a link taken from it is shown to the
// owner as Google's. OmniRoute takes accounts.google.com, forms.gle and
// docs.google.com/forms and nothing else (open-sse/services/
// antigravityVerification.ts, isGoogleVerificationUrl); learning that, a link
// on any other host is dropped.

// VerificationURL returns the link to show the owner when raw is an official
// Google verification or appeal page, and false for any other link. A JSON
// body may escape the slashes, so those are normalized first.
func VerificationURL(raw string) (string, bool) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, `\/`, "/"))
	if raw == "" {
		return "", false
	}

	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") {
		return "", false
	}

	switch strings.ToLower(parsed.Hostname()) {
	case "accounts.google.com", "forms.gle":
		return parsed.String(), true
	case "docs.google.com":
		if strings.HasPrefix(parsed.Path, "/forms/") {
			return parsed.String(), true
		}
	}

	return "", false
}
