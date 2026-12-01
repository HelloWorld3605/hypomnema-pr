package listening

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Issue #1603: a TikTok refusal's cause does not hang on the order its attempts came in. The account refused before
// yt-dlp refused is not reached through a search, the account's refusal stopping yt-dlp (#1571), so its attempts are
// made here.
func TestTikTokRefusalIsTheAccountsInEitherOrder(t *testing.T) {
	until := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	account := Attempt{Backend: BackendWebAPI, Result: string(CodeRefused), Detail: "TikTok refused the session"}
	ytDlp := Attempt{
		Backend: BackendYtDlp, Result: string(CodeRefused), Detail: "HTTP Error 403", Until: until.Format(time.RFC3339),
	}

	for name, streams := range map[string][]Stream{
		"yt-dlp first, one stream":  {{Code: CodeRefused, Tried: []Attempt{ytDlp, account}}},
		"account first, one stream": {{Code: CodeRefused, Tried: []Attempt{account, ytDlp}}},
		"yt-dlp first, two streams": {
			{Code: CodeRefused, Tried: []Attempt{ytDlp}}, {Code: CodeRefused, Tried: []Attempt{account}},
		},
		"account first, two streams": {
			{Code: CodeRefused, Tried: []Attempt{account}}, {Code: CodeRefused, Tried: []Attempt{ytDlp}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cause, routes, _, ok := tiktokRefusal(streams)
			assert.True(t, ok)
			assert.Empty(t, routes, "the account's refusal wins")
			assert.Equal(t, BackendWebAPI, cause.Backend)
		})
	}
}
