package orchestration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/artifactpack"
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
	// Secret names, no credential.
	sudo, model := ReadVersion{Secret: "sudo-zm"}, ReadVersion{Secret: "vmap-llm-nonprod"} //nolint:gosec // G101
	assert.Equal(t, []ReadVersion{sudo, model}, byTool)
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

// Scenario (issue #2020): a message queued before a secret is read is masked when dequeued into the chat (both via
// SendQueuedNow and TakeChatQueue), and the chat's auto-title is masked too.
func TestQueuedMessageIsMaskedOnDequeue(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	mask := secretmask.New()
	s.mask = mask
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, DefaultBotID, "")
	require.NoError(t, err)

	q1, err := s.QueueChatMessage(ctx, chat.ID, NewChatMessage{Role: ChatOwner, Text: "first " + fakeVaultValue})
	require.NoError(t, err)
	_, err = s.QueueChatMessage(ctx, chat.ID, NewChatMessage{Role: ChatOwner, Text: "second " + fakeVaultValue})
	require.NoError(t, err)

	// Secret is read while the messages wait in the queue.
	mask.Add(fakeVaultValue)

	msg1, err := s.SendQueuedNow(ctx, chat.ID, q1.ID)
	require.NoError(t, err)
	assert.Equal(t, "first ***", msg1.Text)
	assert.NotContains(t, msg1.Text, fakeVaultValue)

	n, err := s.TakeChatQueue(ctx, chat.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	msgs, err := s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Equal(t, "first ***", msgs[0].Text)
	assert.Equal(t, "second ***", msgs[1].Text)

	got, err := s.GetChat(ctx, chat.ID)
	require.NoError(t, err)
	assert.NotContains(t, got.Title, fakeVaultValue)
	assert.Contains(t, got.Title, "***")
}

// Scenario (review round 1 of PR #1789): a 3-byte value, and a 3-byte line of a multi-line value, are masked in a
// chat as GitHub Actions' runner masks any non-empty value and each line of one (SecretMasker.cs:78-110,
// Worker.cs:159-172). Made-up values only.
func TestShortValuesAndShortLinesAreMaskedInAChat(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	mask := secretmask.New()
	s.mask = mask
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, DefaultBotID, "")
	require.NoError(t, err)

	mask.Add("q7z")
	mask.Add("first-fake-line\nk9w\nlast-fake-line")

	_, err = s.AddChatMessages(ctx, chat.ID, NewChatMessage{Role: ChatCoordinator, Text: "pin q7z, line k9w"})
	require.NoError(t, err)

	msgs, err := s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "pin ***, line ***", msgs[0].Text)
}

// Scenario (review round 1 of PR #1789): a background command printed a value an agent read; its wake-up keeps
// ***. Its output is the end of a longer output, so a value cut at the start of that end is masked too.
func TestABackgroundCommandsWakeKeepsAReadValueMasked(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	mask := secretmask.New()
	w.s.mask = mask
	ctx := t.Context()

	mask.Add(fakeVaultValue)

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)
	require.NoError(t, w.s.StartBackground(ctx, chat.ID, "pi-1", "bg_aaaaaa"))
	require.NoError(t, w.s.StartBackground(ctx, chat.ID, "pi-1", "bg_bbbbbb"))

	code := 0
	_, err = w.s.EndBackground(ctx, chat.ID, BackgroundEnd{ID: "bg_aaaaaa", ExitCode: &code,
		Output: "token=" + fakeVaultValue})
	require.NoError(t, err)

	// The tail begins inside the value: its last 9 bytes, then more output.
	_, err = w.s.EndBackground(ctx, chat.ID, BackgroundEnd{ID: "bg_bbbbbb", ExitCode: &code,
		Output: fakeVaultValue[len(fakeVaultValue)-9:] + " done", OutputBytes: 9000, OutputFile: "/x/bg.log"})
	require.NoError(t, err)

	waiting, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, waiting, 2)
	assert.Contains(t, waiting[0].Text, "token=***")
	assert.NotContains(t, waiting[0].Text, fakeVaultValue)
	assert.Contains(t, waiting[1].Text, "*** done"[:3]+" done")
	assert.NotContains(t, waiting[1].Text, fakeVaultValue[len(fakeVaultValue)-9:])
}

// Scenario (review round 1 of PR #1789): an artifact shown after a read keeps *** in its title, its chat message
// and its HTML; a file that is not text and holds the value is refused, as it cannot be filtered.
func TestAnArtifactKeepsAReadValueMaskedOrIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	mask := secretmask.New()
	w.s.mask = mask
	ctx := t.Context()

	mask.Add(fakeVaultValue)

	chat, err := w.s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	pi := ArtifactMaker{Bot: chat.Bot, Chat: chat.ID}

	a, _, err := w.s.ShowArtifact(ctx, pi, ShowArtifact{Title: "Key " + fakeVaultValue,
		Pack: page(t, "<p>key "+fakeVaultValue+"</p>")})
	require.NoError(t, err)
	assert.Equal(t, "Key ***", a.Title)

	msgs, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "Key ***", msgs[0].Text)

	f, err := w.s.ReadArtifactFile(ctx, a.ID, a.Revision, "index.html")
	require.NoError(t, err)
	assert.Equal(t, "<p>key ***</p>", string(f.Data))

	// An opaque file cannot be scanned reliably, even when the raw bytes have no literal match.
	binary := []byte{0x89, 'P', 'N', 'G', 0, 0}
	_, _, err = w.s.ShowArtifact(ctx, pi, ShowArtifact{Title: "Chart",
		Pack: page(t, "<img src=a.png>", artifactpack.File{Path: "a.png", Data: binary})})
	require.ErrorIs(t, err, ErrInvalid)

	_, _, err = w.s.ShowArtifact(ctx, pi, ShowArtifact{Title: "Unsafe path",
		Pack: page(t, "<p>hello</p>", artifactpack.File{Path: fakeVaultValue + ".txt", Data: []byte("notes")})})
	require.ErrorIs(t, err, ErrInvalid)
	assert.NotContains(t, err.Error(), fakeVaultValue)

	list, err := w.s.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, list, 1, "neither rejected artifact was published")
}

// A result outlives the raw transcript. A stopped Dispatch with only raw items releases the sealed version
// after those items expire. Rewrapping must cover the retired versions in both cases.
func TestReadVersionRetentionFollowsDispatchOutput(t *testing.T) {
	t.Parallel()

	for _, keepResult := range []bool{false, true} {
		name := "raw transcript only"
		if keepResult {
			name = "durable result"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			w := newWorld(t)
			w.s.destroyUnusedMaskVersions = vault.DestroyUnusedMaskVersionsTx
			key, err := vault.GenerateKey("first")
			require.NoError(t, err)
			keys, err := vault.ParseKeyring(key, "first")
			require.NoError(t, err)
			v := testVaultWith(w.db, keys)
			const name = "dispatch-retention"

			_, err = v.Create(ctx, vault.NewSecret{Name: name, Kind: vault.KindGeneric,
				Payload: vault.Payload{vault.KeyValue: fakeVaultValue}})
			require.NoError(t, err)
			opened, err := v.Open(ctx, name)
			require.NoError(t, err)

			task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "report a result"})[0]
			d, call := w.start(task.ID)
			require.NoError(t, w.s.RecordSecretRead(ctx, name, SecretReadBy{
				Actor: SecretReadByDispatch, Tool: true, DispatchID: d.ID, VersionID: opened.VersionID,
			}))

			require.NoError(t, v.Delete(ctx, name))
			_, err = v.OpenVersion(ctx, opened.VersionID)
			require.ErrorIs(t, err, vault.ErrNotFound, "the live version API never returns a retired version")
			require.ErrorIs(t, w.s.RecordSecretRead(ctx, name, SecretReadBy{
				Actor: SecretReadByDispatch, Tool: true, DispatchID: d.ID, VersionID: opened.VersionID,
			}), ErrNotFound, "a read racing deletion may not commit after its version leaves the live vault")

			next, err := vault.GenerateKey("next")
			require.NoError(t, err)
			keys, err = vault.ParseKeyring(key+","+next, "next")
			require.NoError(t, err)
			rewrapped, err := testVaultWith(w.db, keys).Rewrap(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, rewrapped)
			keys, err = vault.ParseKeyring(next, "next")
			require.NoError(t, err)
			restarted := testVaultWith(w.db, keys)

			w.s.mask = secretmask.New()
			retired, err := restarted.OpenVersionForMask(ctx, opened.VersionID)
			require.NoError(t, err, "the retired version opens with only the new root key")
			w.s.mask.Add(retired.Payload[vault.KeyValue])

			if keepResult {
				require.NoError(t, w.finish(call, success(fakeVaultValue)))
			} else {
				require.NoError(t, w.s.CancelTask(ctx, task.ID))
				require.NoError(t, w.s.ReportStopped(ctx, w.again(call)))
			}
			require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

			_, err = w.s.AddItems(ctx, w.node.ID, d.ID, []Item{{Seq: 1, Kind: ItemNotice, Text: fakeVaultValue}})
			require.NoError(t, err)
			before, err := w.s.ListItems(ctx, d.ID, 0, 0, 0)
			require.NoError(t, err)
			require.Len(t, before.Items, 1)
			assert.Equal(t, "***", before.Items[0].Text)

			w.reap()
			_, err = restarted.OpenVersionForMask(ctx, opened.VersionID)
			require.NoError(t, err, "the transcript is still present")

			w.advance(ItemRetention + time.Second)
			w.reap()
			after, err := w.s.ListItems(ctx, d.ID, 0, 0, 0)
			require.NoError(t, err)
			assert.Empty(t, after.Items)

			_, err = restarted.OpenVersionForMask(ctx, opened.VersionID)
			if keepResult {
				require.NoError(t, err)
				assert.Equal(t, "***", w.dispatchOf(d.ID).Result.Summary)
			} else {
				require.ErrorIs(t, err, vault.ErrNotFound, "the last retained output was pruned")
			}
		})
	}
}
