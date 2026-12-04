package mcpclient_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
)

// Scenario (issue #1772, decision 20): a delivery is verified over its raw bytes before anything of it is read
// (Standard Webhooks, as OpenClaw's verifyWebhook): the signature of the secret given, within five minutes of now.
// A body changed by one byte, another secret, an old or a future timestamp, or a missing header does not verify;
// a second, rotated signature beside the right one does.
func TestAWebhookDeliveryVerifiesOnlyWithItsSecretAndFreshTimestamp(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	secret, other := mcpclient.NewWebhookSecret(), mcpclient.NewWebhookSecret()
	body := []byte(`{"eventId":"e1","name":"page.changed","timestamp":"2026-12-04T10:00:00Z","data":{}}`)

	require.True(t, strings.HasPrefix(secret, "whsec_"))
	assert.NotEqual(t, secret, other, "each secret is random")

	header := mcpclient.SignWebhook(secret, "msg_1", now, body)
	id, err := mcpclient.VerifyWebhook(header, body, secret, now.Add(4*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, "msg_1", id)

	changed := append([]byte{}, body...)
	changed[len(changed)-2] = ' '

	for name, check := range map[string]func() error{
		"another body": func() error {
			_, err := mcpclient.VerifyWebhook(header, changed, secret, now)

			return err
		},
		"another secret": func() error {
			_, err := mcpclient.VerifyWebhook(header, body, other, now)

			return err
		},
		"too old": func() error {
			_, err := mcpclient.VerifyWebhook(header, body, secret, now.Add(6*time.Minute))

			return err
		},
		"from the future": func() error {
			_, err := mcpclient.VerifyWebhook(header, body, secret, now.Add(-6*time.Minute))

			return err
		},
		"no id": func() error {
			h := header.Clone()
			h.Del("Webhook-Id")

			_, err := mcpclient.VerifyWebhook(h, body, secret, now)

			return err
		},
		"a secret that is not whsec_": func() error {
			_, err := mcpclient.VerifyWebhook(header, body, strings.TrimPrefix(secret, "whsec_"), now)

			return err
		},
	} {
		require.ErrorIs(t, check(), mcpclient.ErrWebhookAuth, name)
	}

	rotated := header.Clone()
	rotated.Set("Webhook-Signature", mcpclient.SignWebhook(other, "msg_1", now, body).Get("Webhook-Signature")+" "+
		header.Get("Webhook-Signature"))

	_, err = mcpclient.VerifyWebhook(rotated, body, secret, now)
	assert.NoError(t, err, "one of the signatures is the secret's")
}

// Scenario: a verified body is an event occurrence or a control envelope, bounded as OpenClaw bounds them; what is
// neither is refused.
func TestADeliveryIsAnEventOrAControlEnvelope(t *testing.T) {
	t.Parallel()

	event, err := mcpclient.ParseDelivery([]byte(`{"eventId":"e1","name":"page.changed",` +
		`"timestamp":"2026-12-04T10:00:00Z","data":{"page":"/a","n":1},"cursor":"c9"}`))
	require.NoError(t, err)
	assert.Equal(t, mcpclient.DeliveryEvent, event.Kind)
	assert.Equal(t, "e1", event.EventID)
	assert.Equal(t, "page.changed", event.Name)
	assert.Equal(t, "/a", event.Data["page"])
	require.NotNil(t, event.Cursor)
	assert.Equal(t, "c9", *event.Cursor)

	noReplay, err := mcpclient.ParseDelivery([]byte(`{"eventId":"e2","name":"x","timestamp":"2026-12-04T10:00:00Z",` +
		`"data":{},"cursor":null}`))
	require.NoError(t, err)
	assert.Nil(t, noReplay.Cursor, "a type without replay has no cursor")

	verification, err := mcpclient.ParseDelivery([]byte(`{"type":"verification","challenge":"n0nce"}`))
	require.NoError(t, err)
	assert.Equal(t, mcpclient.DeliveryVerification, verification.Kind)
	assert.Equal(t, "n0nce", verification.Challenge)

	ended, err := mcpclient.ParseDelivery([]byte(`{"type":"terminated","error":{"code":-32024,"message":"Forbidden"}}`))
	require.NoError(t, err)
	assert.Equal(t, mcpclient.DeliveryTerminated, ended.Kind)
	assert.EqualValues(t, mcpclient.EventsForbidden, ended.ErrorCode)

	for _, bad := range []string{
		`not json`,
		`{"type":"surprise"}`,
		`{"eventId":"","name":"x","timestamp":"2026-12-04T10:00:00Z","data":{}}`,
		`{"eventId":"e","name":"x","timestamp":"yesterday","data":{}}`,
		`{"eventId":"e","name":"x","timestamp":"2026-12-04T10:00:00Z","data":[1]}`,
		`{"eventId":"e","name":"x","timestamp":"2026-12-04T10:00:00Z"}`,
		`{"eventId":"e","name":"x","timestamp":"2026-12-04T10:00:00Z","data":{},"cursor":"` +
			strings.Repeat("c", 16<<10+1) + `"}`,
	} {
		_, err := mcpclient.ParseDelivery([]byte(bad))
		assert.ErrorIs(t, err, mcpclient.ErrBadDelivery, bad[:min(len(bad), 60)])
	}
}

// Scenario: an event's payload goes through the redactor the tool results go through: what it repeats of the
// headers the server was sent, of the signing secret and of any Bearer value is hidden; a key that holds a
// credential is dropped.
func TestAnEventsPayloadHasTheServersCredentialsHidden(t *testing.T) {
	t.Parallel()

	const key = "ctx7sk-0123456789abcdef"

	secret := mcpclient.NewWebhookSecret()
	r := mcpclient.Server{Headers: map[string]string{"Authorization": "Bearer " + key}}.Redactor(secret)

	got := r.HideValue(map[string]any{
		"note":  "the key is " + key + " and the secret " + secret,
		"other": "Authorization: Bearer some-other-token",
		key:     "a key that is a credential",
		"list":  []any{"plain", key},
	})

	out, ok := got.(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, out, key)
	assert.Equal(t, "the key is [REDACTED] and the secret [REDACTED]", out["note"])
	assert.Equal(t, "Authorization: Bearer [REDACTED]", out["other"])
	assert.Equal(t, []any{"plain", "[REDACTED]"}, out["list"])
	assert.Equal(t, "plain", r.Hide("plain"))
}
