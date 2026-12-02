package opencodefree

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// Credential is the bearer the free tier is called with: there is no account and no key (decision 1 of issue
	// #1706, from OmniRoute opencodeFreeTierContract.ts:314 FREE_TIER_PUBLIC_CREDENTIAL and 9Router
	// executors/opencode-zen.js:283 `Bearer public`).
	Credential = "public"
	// Version is the CLI version the request names (OmniRoute utils/opencodeCliVersion.ts:25
	// OPENCODE_CLI_VERSION_FALLBACK and 9Router opencode-zen.js:18 OPENCODE_UA, both 1.18.31; the free tier asks for
	// 1.17 or later).
	Version = "1.18.31"
	// Path is where a free model's chat is sent, under the relay's origin, which re-sends it to opencode.ai with the
	// path kept (OmniRoute opencodeRelay.ts freeTierDispatchBase and opencodeFreeTierContract.ts:248
	// FREE_TIER_INFERENCE_BASE_URL).
	Path = "/inference/v1/chat/completions"

	// client and project are the CLI's x-opencode-client and x-opencode-project (OmniRoute
	// utils/opencodeHeaders.ts resolveOpencodeCliDefaults, 9Router opencode-zen.js:280-281).
	client  = "desktop"
	project = "global"
)

// base62 is the alphabet of the random half of OpenCode's ids (9Router opencode-zen.js:20, OmniRoute
// opencodeHeaders.ts BASE62).
const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const (
	mask48 = 1<<48 - 1
	mask36 = 1<<36 - 1
	dayMs  = 86_400_000
)

// Header is what a free model's request carries (decision 4 of issue #1706, from 9Router opencode-zen.js:268-293 and
// OmniRoute executors/opencode.ts:1620-1650 with utils/opencodeHeaders.ts applyCliDefaults): the public credential,
// the CLI's User-Agent, client and project, the conversation's session, the request's own id, and a stream.
func Header(session, request string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+Credential)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	h.Set("User-Agent", "opencode/"+Version)
	h.Set("X-Opencode-Client", client)
	h.Set("X-Opencode-Project", project)
	h.Set("X-Opencode-Session", session)
	h.Set("X-Opencode-Request", request)

	return h
}

// Session is the x-opencode-session of a conversation, minted as the CLI mints one (OmniRoute
// opencodeHeaders.ts:196-231 canonicalId, relay mode): `ses_`, 12 hex of OpenCode's descending id
// ~(ms*0x1000 + 1) over 48 bits, and 14 base62. The free tier decodes the 12 hex and, behind the relay, refuses a
// time far from now (OmniRoute, measured 2026-11-05), so ms is the start of today (UTC) less a part of a day taken
// from the conversation's hash: one conversation keeps one session through a day, as the CLI keeps one.
func Session(seed string, now time.Time) string {
	sum := sha256.Sum256([]byte("opencode\x00ses_\x00" + seed))

	// The top 36 bits of the hash's first five bytes (OmniRoute's `hashed`).
	hashed := (uint64(sum[0])<<28 | uint64(sum[1])<<20 | uint64(sum[2])<<12 | uint64(sum[3])<<4 |
		uint64(sum[4])>>4) & mask36

	ms := uint64(now.UnixMilli())
	ts := ((ms/dayMs)*dayMs - hashed%dayMs) & mask36

	return fmt.Sprintf("ses_%012x%s", descending(ts), base62Of(sum[6:20]))
}

// RequestID is a request's x-opencode-request, a new one each request (9Router opencode-zen.js:57-66
// generateRequestId): `msg_`, 12 hex of ms*0x1000 + 1 over 48 bits, and 14 base62 from random.
func RequestID(now time.Time, random io.Reader) (string, error) {
	var b [14]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return "", fmt.Errorf("making a request id: %w", err)
	}

	value := (uint64(now.UnixMilli())*0x1000 + 1) & mask48

	var prefix [8]byte
	binary.BigEndian.PutUint64(prefix[:], value)

	return "msg_" + hex.EncodeToString(prefix[2:]) + base62Of(b[:]), nil
}

// descending is OpenCode's Identifier.descending over 48 bits with the counter 1: ~(ts<<12 | 1).
func descending(ts uint64) uint64 {
	return ^(ts<<12 | 1) & mask48
}

// base62Of writes each byte as one base62 letter, the byte modulo 62, as both references do.
func base62Of(b []byte) string {
	out := make([]byte, len(b))
	for i, c := range b {
		out[i] = base62[int(c)%len(base62)]
	}

	return string(out)
}
