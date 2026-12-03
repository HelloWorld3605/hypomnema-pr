package orchestration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// fakeVaultValue is a made-up key, no real credential.
const fakeVaultValue = "sk-fake-orchestration-0123456789"

// Scenario (issue #1785): every read of a secret's value is kept with who read it and where, never the value; the
// owner lists the newest of one secret or of all, and the secrets read through the agents' tool are named so the
// control plane masks them again when it starts. An unknown reader is refused.
func TestEachSecretReadIsKeptWithWhoReadItAndWhere(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	// Made-up readers, no credential.
	bot := SecretReadBy{ //nolint:gosec // G101: a reader's name, no credential
		TokenID: "bot vmap in chat cht_1", Actor: SecretReadByBot, Tool: true, Bot: "bot_vmap", ChatID: "cht_1",
	}
	dispatch := SecretReadBy{ //nolint:gosec // G101: a reader's name, no credential
		TokenID: "dispatch dsp_gone", Actor: SecretReadByDispatch, Tool: true, DispatchID: "dsp_gone",
	}

	for _, r := range []struct {
		secret string
		by     SecretReadBy
	}{
		{"github-token", SecretReadBy{TokenID: "tok_owner", Actor: SecretReadByOwner}},
		{"github-token", SecretReadBy{TokenID: "host", Actor: SecretReadByHost}},
		{"vmap-llm-nonprod", bot},
		{"sudo-zm", dispatch},
	} {
		require.NoError(t, s.RecordSecretRead(ctx, r.secret, r.by))
	}

	require.ErrorIs(t, s.RecordSecretRead(ctx, "x", SecretReadBy{Actor: "stranger"}), ErrInvalid)

	all, err := s.SecretReads(ctx, "", 10)
	require.NoError(t, err)
	require.Len(t, all, 4)
	assert.Equal(t, "sudo-zm", all[0].Secret, "newest first")
	assert.Equal(t, "dsp_gone", all[0].DispatchID)
	assert.Empty(t, all[0].RunID, "a Dispatch that is not there names no Run")
	assert.Equal(t, SecretReadByBot, all[1].Actor)
	assert.Equal(t, "cht_1", all[1].ChatID)
	assert.Equal(t, "bot_vmap", all[1].Bot)
	assert.True(t, all[1].Tool)
	assert.Equal(t, SecretReadByHost, all[2].Actor)
	assert.False(t, all[2].Tool)

	one, err := s.SecretReads(ctx, "github-token", 10)
	require.NoError(t, err)
	assert.Len(t, one, 2)

	byTool, err := s.SecretsReadByTool(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"sudo-zm", "vmap-llm-nonprod"}, byTool)
}

// Scenario (issue #1785): once an agent read a value, the chat keeps it as ***: a Bot's reply, its tool call's
// result in the message's parts, and the owner's message, queued or not.
func TestAReadValueIsKeptMaskedInAChat(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	mask := secretmask.New()
	s.mask = mask
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, DefaultBotID, "")
	require.NoError(t, err)

	mask.Add(fakeVaultValue)

	parts, err := json.Marshal([]map[string]any{
		{"type": "tool", "name": "secret_read", "output": fakeVaultValue},
	})
	require.NoError(t, err)

	_, err = s.AddChatMessages(ctx, chat.ID,
		NewChatMessage{Role: ChatOwner, Text: "use " + fakeVaultValue},
		NewChatMessage{Role: ChatTool, Text: "read it", Parts: parts},
		NewChatMessage{Role: ChatCoordinator, Text: "The key is " + fakeVaultValue + "."})
	require.NoError(t, err)

	_, err = s.QueueChatMessage(ctx, chat.ID, NewChatMessage{Role: ChatOwner, Text: "again " + fakeVaultValue})
	require.NoError(t, err)

	msgs, err := s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 3)

	for _, m := range msgs {
		assert.NotContains(t, m.Text, fakeVaultValue)
		assert.NotContains(t, string(m.Parts), fakeVaultValue)
	}

	assert.Equal(t, "The key is ***.", msgs[2].Text)
	assert.JSONEq(t, `[{"type":"tool","name":"secret_read","output":"***"}]`, string(msgs[1].Parts))

	queued, err := s.ChatQueue(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, queued, 1)
	assert.Equal(t, "again ***", queued[0].Text)
}
