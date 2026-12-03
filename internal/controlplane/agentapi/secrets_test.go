package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Made-up secrets only: none is a real credential.
const (
	fakeAPIKey  = "sk-fake-nonprod-0123456789" //nolint:gosec // G101: a made-up value
	fakeSudoPwd = "fake-sudo-pass"             //nolint:gosec // G101: a made-up value
)

// vaultOf stands for the control plane's wiring over the vault (controlplane/agentsecrets.go): it records each read
// and registers its values to be masked before it answers, as the wiring does.
type vaultOf struct {
	svc     *orchestration.Service
	mask    *secretmask.Masker
	secrets map[string]map[string]string
}

func (v vaultOf) Names(context.Context) ([]agentapi.SecretName, error) {
	var out []agentapi.SecretName

	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range v.secrets {
			if !yield(n) {
				return
			}
		}
	}) {
		out = append(out, agentapi.SecretName{Name: name, Kind: "generic", Keys: []string{"value"}})
	}

	return out, nil
}

func (v vaultOf) Read(ctx context.Context, name string, by orchestration.SecretReadBy) (map[string]string, error) {
	values, ok := v.secrets[name]
	if !ok {
		return nil, fmt.Errorf("%w: no secret %s", orchestration.ErrNotFound, name)
	}

	if err := v.svc.RecordSecretRead(ctx, name, by); err != nil {
		return nil, err
	}

	for _, value := range values {
		v.mask.Add(value)
	}

	return values, nil
}

// ChatForms gives the forms of the values read through the tool in a chat, as the wiring does.
func (v vaultOf) ChatForms(ctx context.Context, chatID string) ([]agentapi.MaskForm, error) {
	reads, err := v.svc.SecretsReadInChat(ctx, chatID)
	if err != nil {
		return nil, err
	}

	var out []agentapi.MaskForm

	for _, r := range reads {
		for _, value := range v.secrets[r.Secret] {
			for _, f := range secretmask.Forms(value) {
				out = append(out, agentapi.MaskForm{Placeholder: "«secret " + r.Secret + "»", Text: f.Text})
			}
		}
	}

	return out, nil
}

func newSecretsWorld(t *testing.T) (*world, *secretmask.Masker) {
	t.Helper()

	var api *agentapi.Server

	w := newWorldWith(t, 0, func(a *agentapi.Server) { api = a })
	mask := secretmask.New()
	api.WithSecrets(vaultOf{svc: w.svc, mask: mask, secrets: map[string]map[string]string{
		"vmap-llm-nonprod": {"value": fakeAPIKey},
		"sudo-zm":          {"value": fakeSudoPwd},
	}}, mask)

	return w, mask
}

// Scenario (issue #1785; the owner's decision of 2026-12-03): a Bot's pi, a worker and the owner each list the
// vault's secrets, names only, and read one, the sudo password included; no grant is asked. Each read is recorded
// with who read it and where: the Bot and its chat, the Dispatch and its Run, the owner's token. The coordinator
// token has no tools and gets none.
func TestEveryBotWorkerAndTheOwnerListAndReadTheVaultsSecrets(t *testing.T) {
	t.Parallel()

	w, _ := newSecretsWorld(t)
	ctx := t.Context()

	pi, chatID := w.botPi(orchestration.Bot{Name: "vmap"})
	worker := w.workerOf("node_a", "")
	_, owner, err := w.svc.AddToken(ctx, "laptop", bearertoken.Owner)
	require.NoError(t, err)
	_, coordinator, err := w.svc.AddToken(ctx, "coordinator", bearertoken.Coordinator)
	require.NoError(t, err)

	for _, key := range []string{pi, worker, owner} {
		assert.Subset(t, toolNames(w.tools(key)), agenttool.SecretTools)

		_, listed, isError := w.use(key, agenttool.ToolSecretList, `{}`)
		require.False(t, isError, listed)
		assert.Contains(t, listed, "vmap-llm-nonprod (generic: value)")
		assert.Contains(t, listed, "sudo-zm")
		assert.NotContains(t, listed, fakeAPIKey, "a list never holds a value")
		assert.NotContains(t, listed, fakeSudoPwd)

		_, value, isError := w.use(key, agenttool.ToolSecretRead, `{"name":"vmap-llm-nonprod"}`)
		require.False(t, isError, value)
		assert.Equal(t, fakeAPIKey, value, "the one answer left whole is the value asked for")
	}

	_, value, isError := w.use(worker, agenttool.ToolSecretRead, `{"name":"sudo-zm"}`)
	require.False(t, isError)
	assert.Equal(t, fakeSudoPwd, value)

	_, text, isError := w.use(pi, agenttool.ToolSecretRead, `{"name":"missing"}`)
	assert.True(t, isError)
	assert.Contains(t, text, "no secret missing")

	assert.NotContains(t, toolNames(w.tools(coordinator)), agenttool.ToolSecretRead)
	status, _ := w.call(http.MethodPost, agenttool.PathToolsCall, coordinator,
		agenttool.BrowserCall{Tool: agenttool.ToolSecretRead, Arguments: []byte(`{"name":"sudo-zm"}`)})
	assert.NotEqual(t, http.StatusOK, status, "the coordinator token reads no secret")

	reads, err := w.svc.SecretReads(ctx, "", 10)
	require.NoError(t, err)
	require.Len(t, reads, 4)

	session, err := w.svc.AgentSessionOf(ctx, worker)
	require.NoError(t, err)
	dispatch, err := w.svc.GetDispatch(ctx, session.DispatchID)
	require.NoError(t, err)
	task, err := w.svc.GetTask(ctx, dispatch.TaskID)
	require.NoError(t, err)

	byActor := map[string]orchestration.SecretRead{}
	for _, r := range reads {
		assert.True(t, r.Tool)
		byActor[r.Actor+" "+r.Secret] = r
	}

	bot := byActor["bot vmap-llm-nonprod"]
	assert.Equal(t, chatID, bot.ChatID)
	assert.NotEmpty(t, bot.Bot)
	assert.Empty(t, bot.DispatchID)

	dsp := byActor["dispatch sudo-zm"]
	assert.Equal(t, session.DispatchID, dsp.DispatchID)
	assert.Equal(t, task.RunID, dsp.RunID, "a worker's read names its Run")

	own := byActor["owner vmap-llm-nonprod"]
	assert.Empty(t, own.ChatID+own.DispatchID+own.Bot)
	assert.True(t, strings.HasPrefix(own.TokenID, "owner token "), own.TokenID)
}

// Scenario (issue #1785): once a worker has read a key, it is *** in the answer of every other tool and in its
// memory: a note it writes with the key keeps ***, and reading the note back answers *** too.
func TestAReadValueIsMaskedInTheOtherToolsAnswersAndInMemory(t *testing.T) {
	t.Parallel()

	w, mask := newSecretsWorld(t)
	worker := w.workerOf("node_a", "")

	_, text, _ := w.use(worker, agenttool.ToolMemory,
		`{"command":"create","path":"/memories/before.md","file_text":"key `+fakeAPIKey+`"}`)
	require.NotContains(t, text, "Error", text)
	assert.Zero(t, mask.Len(), "nothing is masked before a read")

	_, value, _ := w.use(worker, agenttool.ToolSecretRead, `{"name":"vmap-llm-nonprod"}`)
	require.Equal(t, fakeAPIKey, value)

	_, text, _ = w.use(worker, agenttool.ToolMemory, `{"command":"view","path":"/memories/before.md"}`)
	assert.NotContains(t, text, fakeAPIKey, "a note written before the read is answered masked")
	assert.Contains(t, text, "key ***")

	_, text, _ = w.use(worker, agenttool.ToolMemory,
		`{"command":"create","path":"/memories/after.md","file_text":"the key is `+fakeAPIKey+`"}`)
	require.NotContains(t, text, fakeAPIKey)

	session, err := w.svc.AgentSessionOf(t.Context(), worker)
	require.NoError(t, err)
	dir, err := w.svc.Memories().DispatchDir(t.Context(), session.DispatchID)
	require.NoError(t, err)
	note, err := w.svc.Memories().ReadNote(t.Context(), dir, "/memories/after.md")
	require.NoError(t, err)
	assert.Equal(t, "the key is ***", strings.TrimSpace(note.Text), "a note written after the read keeps ***")
}

// Scenario (review round 1 of PR #1789): a Bot's pi asks which strings its session file keeps out. It gets the values
// read in its own chat, and only those; a chat that read nothing gets none, and a worker, which keeps no session on
// the control plane, is refused.
func TestABotsPiIsToldTheValuesItsChatRead(t *testing.T) {
	t.Parallel()

	w, _ := newSecretsWorld(t)

	pi, _ := w.botPi(orchestration.Bot{Name: "vmap"})
	worker := w.workerOf("node_a", "")

	otherBot, err := w.svc.PutBot(t.Context(), orchestration.Bot{Name: "other"})
	require.NoError(t, err)
	otherChat, err := w.svc.CreateChat(t.Context(), otherBot.ID, "")
	require.NoError(t, err)
	other, err := w.svc.AddBotToken(t.Context(), "pi", otherChat.ID, otherBot.ID)
	require.NoError(t, err)

	_, _, isError := w.use(pi, agenttool.ToolSecretRead, `{"name":"vmap-llm-nonprod"}`)
	require.False(t, isError)

	status, body := w.call(http.MethodGet, agenttool.PathSecretMask, pi, nil)
	require.Equal(t, http.StatusOK, status, string(body))

	var mask agenttool.SecretMask
	require.NoError(t, json.Unmarshal(body, &mask))
	require.NotEmpty(t, mask.Forms)
	assert.Equal(t, fakeAPIKey, mask.Forms[0].Text)
	assert.Equal(t, "«secret vmap-llm-nonprod»", mask.Forms[0].Placeholder)

	status, body = w.call(http.MethodGet, agenttool.PathSecretMask, other, nil)
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"forms":[]}`, string(body), "another chat read nothing")

	status, _ = w.call(http.MethodGet, agenttool.PathSecretMask, worker, nil)
	assert.Equal(t, http.StatusNotFound, status)
}
