package modelgateway_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

func TestWorkerToolsMeterOnceWhenTwoOfferKeysAreLive(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	backend, _ := imageBackend(t, "/images/generations", answerWith(http.StatusOK, codexImageAnswer))
	subs := &imageAccounts{all: []imageAccount{{id: "acc_1", runtime: "codex", plan: "plus"}}}
	g := newImageGateway(t, subs, backend.URL, "")
	logger := slog.New(slog.DiscardHandler)
	const dispatch = "dsp_1"

	first, err := g.svc.AddDispatchKey(ctx, dispatch, "gpt")
	require.NoError(t, err)
	second, err := g.svc.AddDispatchKey(ctx, dispatch, "gpt")
	require.NoError(t, err)
	_, err = g.svc.Authenticate(ctx, first)
	require.NoError(t, err)
	newest, err := g.svc.Authenticate(ctx, second)
	require.NoError(t, err)
	require.Equal(t, dispatch, newest.DispatchID)

	exa := httptest.NewServer(http.HandlerFunc(exaFound))
	t.Cleanup(exa.Close)
	web := modelgateway.WorkerWeb{MeteredWeb: modelgateway.MeteredWeb{
		Web: websearch.New(websearch.Config{
			ExaMCPURL: exa.URL,
			Settings: func(context.Context) (websearch.Settings, error) {
				return websearch.Settings{Off: []string{"parallel", "firecrawl", "tavily", "you"}}, nil
			},
		}),
		Gateway: g.svc, Logger: logger,
	}}
	_, err = web.Search(ctx, dispatch, "test", 1, "")
	require.NoError(t, err)

	images := modelgateway.WorkerImages{Server: g.server, Gateway: g.svc, Logger: logger}
	_, err = images.Make(ctx, dispatch, modelgateway.ImageRequest{Prompt: "a red fox", N: 1, Provider: "codex"})
	require.NoError(t, err)

	soniox := (&fakeSoniox{}).serve(t)
	audio := modelgateway.WorkerAudio{
		Speech: speech.New(speech.Config{
			SonioxTTSURL: soniox.URL + "/tts",
			Keys: func(context.Context) ([]speech.Key, error) {
				return []speech.Key{{Provider: "soniox", Name: "speech-soniox", Value: "sx-key"}}, nil
			},
		}),
		Gateway: g.svc, Logger: logger,
	}
	_, err = audio.Speak(ctx, dispatch, speech.SpeakRequest{Input: "Hello", Voice: "alloy"})
	require.NoError(t, err)

	rows, err := g.svc.ListUsage(ctx, 10)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	models := make([]string, 0, len(rows))
	for _, row := range rows {
		assert.Equal(t, newest.ID, row.KeyID)
		assert.Equal(t, modelgateway.OutcomeOK, row.Outcome)
		models = append(models, row.Model)
	}
	assert.ElementsMatch(t, []string{modelgateway.ModelWebSearch, "image/gpt-image-2", "audio/tts-rt-v2"}, models)
}
