package qoder

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testdata/cosy.json was made with 9router-go's own code at 1ff84c8b (internal/proxy/executor, a throwaway test
// beside qoder.go, run with Go 1.27.4): inside a synctest bubble, so time.Now is 2000-01-01T00:00:00Z, and with
// crypto/rand's stream fixed by testing/cryptotest.SetGlobalRandom(t, 1736) before each of
// buildQoderChatRequestWithAttachments and buildQoderCosyHeaders (the chat's encoded body, then the model list's
// GET). The AES key it drew is recorded by drawing it alone from the same seed. 9router-go marshals Go maps with
// encoding/json/v2, whose key order is not fixed, so the Authorization payload is compared by what it says, and the
// signature by recomputing it over 9router-go's own payload.

type cosyFixture struct {
	Seed        uint64            `json:"seed"`
	AESKey      string            `json:"aes_key"`
	NowMS       int64             `json:"now_ms"`
	Creds       fixtureCreds      `json:"creds"`
	ModelConfig map[string]any    `json:"model_config"`
	Request     string            `json:"request"`
	Payload     string            `json:"payload"`
	ChatURL     string            `json:"chat_url"`
	Encoded     string            `json:"encoded"`
	ChatHeaders map[string]string `json:"chat_headers"`
	ListURL     string            `json:"list_url"`
	ListHeaders map[string]string `json:"list_headers"`
	MachineID   string            `json:"machine_id"`
}

type fixtureCreds struct {
	UserID    string `json:"UserID"`
	AuthToken string `json:"AuthToken"`
}

func readFixture(t *testing.T) cosyFixture {
	t.Helper()

	raw, err := os.ReadFile("testdata/cosy.json")
	require.NoError(t, err)

	var f cosyFixture
	require.NoError(t, json.Unmarshal(raw, &f))

	return f
}

// chatOnly are the headers qodercli adds to a chat besides COSY's.
var chatOnly = []string{
	"Accept", "Accept-Encoding", "Cache-Control", "Content-Type", "User-Agent", "X-Model-Key", "X-Model-Source",
}

// Scenario: the chat's body and the model list's GET are signed with the same key, time and randomness 9router-go
// had. The encoded body is byte for byte 9router-go's; every COSY header is the same, the RSA-wrapped key included;
// the Authorization payload says the same, its user info decrypts to the same identity, and 9router-go's own
// signature is the one this signing computes over its payload.
func TestSigningMatches9RouterGo(t *testing.T) {
	f := readFixture(t)
	creds := Creds{UserID: f.Creds.UserID, AuthToken: f.Creds.AuthToken}

	require.Equal(t, f.Encoded, string(Encode([]byte(f.Payload))), "the encoded body")
	assert.Equal(t, f.MachineID, MachineID(creds.UserID))

	for _, c := range []struct {
		name, url string
		body      []byte
		want      map[string]string
	}{
		{"chat", f.ChatURL, []byte(f.Encoded), f.ChatHeaders},
		{"model list", f.ListURL, nil, f.ListHeaders},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cryptotest.SetGlobalRandom(t, f.Seed)

				got, err := Sign(c.body, c.url, creds, time.Now(), nil)
				require.NoError(t, err)

				want := map[string]string{}
				for name, value := range c.want {
					want[name] = value
				}

				for _, name := range chatOnly {
					delete(want, name)
				}

				for _, h := range []map[string]string{want, got} {
					assert.True(t, strings.HasPrefix(h["Authorization"], "Bearer COSY."))
				}

				gotAuth, wantAuth := got["Authorization"], want["Authorization"]
				delete(got, "Authorization")
				delete(want, "Authorization")
				assert.Equal(t, want, got, "the COSY headers")

				gotPayload, gotSig := splitAuthorization(t, gotAuth)
				wantPayload, wantSig := splitAuthorization(t, wantAuth)

				assert.Equal(t, readPayload(t, wantPayload, f.AESKey), readPayload(t, gotPayload, f.AESKey))

				for _, p := range []struct{ payload, sig string }{{wantPayload, wantSig}, {gotPayload, gotSig}} {
					assert.Equal(t, p.sig, signature(p.payload, want["Cosy-Key"], want["Cosy-Date"], c.body,
						want["Cosy-Sigpath"]))
				}
			})
		})
	}
}

// Scenario: an OpenAI chat request with a system prompt, a tool call, its result and a tool is built into Qoder's
// payload with 9router-go's randomness and time. It is 9router-go's payload, but for the record id, which 9router-go
// hashes over maps marshaled in no fixed order (stableRecordID).
func TestBuildChatMatches9RouterGo(t *testing.T) {
	f := readFixture(t)
	creds := Creds{UserID: f.Creds.UserID, AuthToken: f.Creds.AuthToken}

	synctest.Test(t, func(t *testing.T) {
		client := New(nil, International, func() time.Time { return time.UnixMilli(f.NowMS) })

		cryptotest.SetGlobalRandom(t, f.Seed)

		chat, err := client.BuildChat(t.Context(), []byte(f.Request), "qmodel_latest", f.ModelConfig, creds)
		require.NoError(t, err)

		raw, err := json.Marshal(chat.Payload)
		require.NoError(t, err)

		var got, want map[string]any
		require.NoError(t, json.Unmarshal(raw, &got))
		require.NoError(t, json.Unmarshal([]byte(f.Payload), &want))

		assert.NotEmpty(t, got["chat_record_id"])
		assert.Equal(t, got["chat_record_id"], got["request_set_id"])

		for _, m := range []map[string]any{got, want} {
			delete(m, "chat_record_id")
			delete(m, "request_set_id")
		}

		assert.Equal(t, want, got)
		assert.Equal(t, "system", chat.Source)
		assert.Equal(t, f.ChatURL, client.ChatURL(creds.AuthToken))
	})
}

func splitAuthorization(t *testing.T, header string) (payload, sig string) {
	t.Helper()

	parts := strings.Split(strings.TrimPrefix(header, "Bearer COSY."), ".")
	require.Len(t, parts, 2)

	return parts[0], parts[1]
}

// readPayload decodes a COSY payload, with its user info decrypted (AES-128-CBC, the key as IV).
func readPayload(t *testing.T, payloadB64, key string) map[string]any {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(payloadB64)
	require.NoError(t, err)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))

	info, ok := payload["info"].(string)
	require.True(t, ok)

	sealed, err := base64.StdEncoding.DecodeString(info)
	require.NoError(t, err)

	block, err := aes.NewCipher([]byte(key))
	require.NoError(t, err)

	plain := make([]byte, len(sealed))
	cipher.NewCBCDecrypter(block, []byte(key)).CryptBlocks(plain, sealed)
	plain = plain[:len(plain)-int(plain[len(plain)-1])]

	var identity map[string]any
	require.NoError(t, json.Unmarshal(plain, &identity))

	payload["info"] = identity

	return payload
}
