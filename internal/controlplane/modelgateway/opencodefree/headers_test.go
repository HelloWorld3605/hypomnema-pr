package opencodefree_test

import (
	"bytes"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/opencodefree"
)

// The shapes OpenCode's ids take (9Router opencode-zen.js:19 OPENCODE_SESSION_RE; OmniRoute opencodeHeaders.ts:33
// OPENCODE_REQUEST_PATTERN).
var (
	sessionShape = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
	requestShape = regexp.MustCompile(`^msg_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
)

// Scenario: issue #1706, decision 4. A free model's request carries the public credential, the CLI's User-Agent,
// client and project, the session and request ids, and asks for a stream.
func TestTheHeadersAreTheCLIs(t *testing.T) {
	t.Parallel()

	h := opencodefree.Header("ses_x", "msg_y")

	assert.Equal(t, "Bearer public", h.Get("Authorization"))
	assert.Equal(t, "opencode/1.18.31", h.Get("User-Agent"))
	assert.Equal(t, "desktop", h.Get("X-Opencode-Client"))
	assert.Equal(t, "global", h.Get("X-Opencode-Project"))
	assert.Equal(t, "ses_x", h.Get("X-Opencode-Session"))
	assert.Equal(t, "msg_y", h.Get("X-Opencode-Request"))
	assert.Equal(t, "text/event-stream", h.Get("Accept"))
	assert.Equal(t, "application/json", h.Get("Content-Type"))
}

// Scenario: issue #1706, decision 4. A conversation's session is minted as the CLI mints one: its 12 hex decode, as
// OpenCode's descending id, to the counter 1 and a time less than a day before the start of today, which the free
// tier asks for behind the relay; it stays the same through the day and differs between conversations.
func TestTheSessionIsMintedAsTheCLIMintsIt(t *testing.T) {
	t.Parallel()

	session := opencodefree.Session("chat-1", now)
	require.Regexp(t, sessionShape, session)

	value, err := strconv.ParseUint(session[4:16], 16, 64)
	require.NoError(t, err)

	id := ^value & (1<<48 - 1)
	assert.Equal(t, uint64(1), id&0xfff, "the counter the CLI starts at")

	// The time is kept in 36 bits, so it is read modulo 2^36, as OmniRoute reads one back (opencodeHeaders.ts
	// isRecentSessionValue).
	const mask36 = 1<<36 - 1

	dayStart := uint64(now.Truncate(24*time.Hour).UnixMilli()) & mask36
	age := (dayStart - id>>12) & mask36
	assert.Less(t, age, uint64(86_400_000), "less than a day before today's start: a time the free tier takes as recent")

	assert.Equal(t, session, opencodefree.Session("chat-1", now.Add(10*time.Hour)), "stable through the day")
	assert.NotEqual(t, session, opencodefree.Session("chat-2", now), "one a conversation")
}

// Scenario: issue #1706, decision 4. A request id is `msg_`, the time it is sent as OpenCode's ascending id, and 14
// random base62 letters.
func TestTheRequestIDIsTheTimeAndRandomLetters(t *testing.T) {
	t.Parallel()

	request, err := opencodefree.RequestID(now, bytes.NewReader(bytes.Repeat([]byte{61}, 14)))
	require.NoError(t, err)
	require.Regexp(t, requestShape, request)

	value, err := strconv.ParseUint(request[4:16], 16, 64)
	require.NoError(t, err)
	assert.Equal(t, (uint64(now.UnixMilli())*0x1000+1)&(1<<48-1), value, "the low 48 bits of ms*0x1000+1")
	assert.Equal(t, "zzzzzzzzzzzzzz", request[16:], "byte 61 is base62's last letter")

	_, err = opencodefree.RequestID(now, bytes.NewReader(nil))
	assert.Error(t, err, "no randomness, no id")
}
