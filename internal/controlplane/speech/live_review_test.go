package speech_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech/speechtest"
)

// The review of PR #1733 (issue #1732), round 1: each finding's probe, as the reviewer described it.

// Finding 1: when the recording stops, a VAD commit still on its way comes before the commit that answers the end;
// both are kept, the last words too.
func TestReviewFinishKeepsTheLastCommit(t *testing.T) {
	t.Parallel()

	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		End: func(int) []string {
			return speechtest.Messages(
				speechtest.Committed(speechtest.Word{Text: "Earlier", Start: 0, End: 0.2},
					speechtest.Word{Text: "VAD", Start: 0.2, End: 0.4}, speechtest.Word{Text: "commit.", Start: 0.4, End: 0.6}),
				speechtest.Committed(speechtest.Word{Text: "Final", Start: 0.7, End: 0.8},
					speechtest.Word{Text: "words.", Start: 0.8, End: 0.9}),
			)
		},
	}
	svc := p.service(t)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	live.Finish(t.Context())

	texts := make([]string, 0, 2)
	for _, s := range v.said() {
		texts = append(texts, s.Text)
	}

	assert.Equal(t, []string{"Earlier VAD commit.", "Final words."}, texts)
}

// Finding 2: with the default waits, the provider a broken stream was using hangs its handshake on the new stream;
// once its open times out, the next provider is asked within the same new stream.
func TestReviewReconnectFallsBackAfterHandshakeTimeout(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	elevenLabs := &speechtest.ElevenLabsRealtime{
		Refuse: func(connection int) int {
			if connection > 0 {
				<-release
			}

			return 0
		},
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			return nil, stream == 0 && received > 0
		},
	}
	soniox := &speechtest.Realtime{}
	svc := speech.New(speech.Config{
		Keys:              func(context.Context) ([]speech.Key, error) { return bothKeys(), nil },
		Settings:          func(context.Context) (speech.Settings, error) { return elevenLabsFirst(), nil },
		SonioxRealtimeURL: soniox.Serve(t), ElevenLabsRealtimeURL: elevenLabs.Serve(t),
	})
	t.Cleanup(func() { close(release) })

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
	require.NoError(t, err)
	t.Cleanup(live.Close)

	require.NoError(t, live.Append(tenth()))

	// The first wait is 2 s and an open is given 15 s: Soniox is asked right after.
	require.Eventually(t, func() bool { return len(soniox.Streams()) == 1 }, 25*time.Second, 100*time.Millisecond,
		"Soniox is asked once ElevenLabs's open timed out")
	assert.Equal(t, speech.ProviderSoniox, live.Provider())
}

// Finding 3: the two providers time the same words a little apart (600 and 620 ms). The line kept before the failover
// is not kept again, and the next line keeps its own time.
func TestReviewFallbackDeduplicatesAcrossDifferentWordTimestamps(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			if stream == 0 && received == second {
				return speechtest.Messages(
					speechtest.Committed(speechtest.Word{Text: "Before.", Start: 0.2, End: 0.6}),
					`{"message_type":"quota_exceeded","error":"spent"}`,
				), false
			}

			return nil, false
		},
	}
	p.soniox = &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			if received == 2*second {
				return []string{speechtest.Tokens(true, true,
					speechtest.Token{Text: "Before.", Start: 200, End: 620, Speaker: "1"},
					speechtest.Token{Text: " After.", Start: 1500, End: 1900, Speaker: "1"})}, false
			}

			return nil, false
		},
	}
	svc := p.service(t)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(p.soniox.Streams()) == 1 }, 5*time.Second, 5*time.Millisecond)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) >= 2 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.Segment{
		{Start: 200 * time.Millisecond, End: 600 * time.Millisecond, Text: "Before."},
		{Start: 1500 * time.Millisecond, End: 1900 * time.Millisecond, Text: "After.", Speaker: "1"},
	}, v.said())
}

// Finding 4: ElevenLabs runs out of credits after a second and keeps no line; Soniox is sent that second again and
// keeps the only line. The second is counted on Soniox, which heard it, not on ElevenLabs.
func TestReviewFallbackCountsProviderThatHearsReplay(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			if stream == 0 && received == second {
				return []string{`{"message_type":"quota_exceeded","error":"spent"}`}, false
			}

			return nil, false
		},
	}
	p.soniox = &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			if received == second {
				return []string{speechtest.Tokens(true, true,
					speechtest.Token{Text: "Only line.", Start: 100, End: 900, Speaker: "1"})}, false
			}

			return nil, false
		},
	}
	svc := p.service(t)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) == 1 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.LiveUsage{
		{Provider: speech.ProviderElevenLabs, Model: speech.ElevenLabsRealtimeModel},
		{Provider: speech.ProviderSoniox, Model: speech.SonioxRealtimeModel, Audio: time.Second},
	}, live.Usage())
}

// Finding 5: the live models are those ElevenLabs's GET /v1/models lists: a realtime model it does not list is not
// offered.
func TestReviewLiveCatalogUsesListModelsResponse(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)

			return
		}

		_, _ = io.WriteString(w, `[
			{"model_id":"eleven_v4","name":"Eleven v4","can_do_text_to_speech":true,
			 "languages":[{"language_id":"vi","name":"Vietnamese"}]},
			{"model_id":"scribe_v2_realtime","name":"Scribe v2 Realtime","can_do_text_to_speech":false}
		]`)
	}))
	t.Cleanup(srv.Close)

	svc := speech.New(speech.Config{
		Keys: func(context.Context) ([]speech.Key, error) {
			return []speech.Key{{Provider: "elevenlabs", Name: "speech-elevenlabs", Value: "xi"}}, nil
		},
		Settings: func(context.Context) (speech.Settings, error) {
			return speech.Settings{Off: []string{"soniox"}}, nil
		},
		ElevenLabsURL: srv.URL,
	})

	models, failures, err := svc.Models(t.Context())
	require.NoError(t, err)
	assert.Empty(t, failures)

	var live []string

	for _, m := range models {
		if m.Kind == speech.KindLive {
			live = append(live, m.ID)
		}
	}

	assert.Equal(t, []string{"scribe_v2_realtime"}, live)
}

// The review of PR #1733, round 2, the P1: with the default order and waits, Soniox keeps "Before." up to 2.60 s and
// its stream drops; its key is then refused, so ElevenLabs hears the replay and times a new word, "Next", at
// 2.58-2.75 s, a little before the old end. The duplicate is dropped; the new word is kept.
func TestRound2DefaultOrderKeepsNextWordAfterSonioxFails(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	soniox := &speechtest.Realtime{
		Refuse: func(connection int) int {
			if connection > 0 {
				return http.StatusUnauthorized
			}

			return 0
		},
		Answer: func(stream int, _ map[string]any, received int) ([]string, bool) {
			if stream == 0 && received == 3*second {
				return []string{speechtest.Tokens(true, true,
					speechtest.Token{Text: "Before.", Start: 2000, End: 2600, Speaker: "1"})}, true
			}

			return nil, false
		},
	}
	elevenLabs := &speechtest.ElevenLabsRealtime{
		Answer: func(_ int, _ url.Values, received int) ([]string, bool) {
			if received == 3*second {
				return speechtest.Messages(speechtest.Committed(
					speechtest.Word{Text: "Before.", Start: 2.0, End: 2.6},
					speechtest.Word{Text: "Next", Start: 2.58, End: 2.75},
					speechtest.Word{Text: "item.", Start: 2.75, End: 2.9},
				)), false
			}

			return nil, false
		},
	}
	svc := speech.New(speech.Config{
		Keys:              func(context.Context) ([]speech.Key, error) { return bothKeys(), nil },
		SonioxRealtimeURL: soniox.Serve(t), ElevenLabsRealtimeURL: elevenLabs.Serve(t),
	})
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)
	t.Cleanup(live.Close)

	for range 30 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) >= 2 }, 15*time.Second, 10*time.Millisecond)

	assert.Equal(t, []speech.Segment{
		{Start: 2 * time.Second, End: 2600 * time.Millisecond, Text: "Before.", Speaker: "1"},
		{Start: 2580 * time.Millisecond, End: 2900 * time.Millisecond, Text: "Next item."},
	}, v.said())
	assert.Equal(t, speech.ProviderElevenLabs, live.Provider())
}

// The review of PR #1733, round 2, a P2: a partial transcript that comes after the end's commit does not hold the
// stop for the 15 s bound; the stream ends within the 2 s grace, the last words kept.
func TestRound2EndQuietWithLatePartial(t *testing.T) {
	t.Parallel()

	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		End: func(int) []string {
			return append(speechtest.Messages(speechtest.Committed(speechtest.Word{Text: "Final.", Start: 0.1, End: 0.4})),
				speechtest.Partial("um"))
		},
	}
	svc := p.service(t)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)
	require.NoError(t, live.Append(tenth()))

	started := time.Now()

	live.Finish(t.Context())

	assert.Less(t, time.Since(started), 5*time.Second, "the grace, not the 15 s bound")
	require.Len(t, v.said(), 1)
	assert.Equal(t, "Final.", v.said()[0].Text)
}

// The review of PR #1733, round 2, a P2: Soniox times the replayed word from the old end on (600-660 ms after
// ElevenLabs's 200-600 ms); it is still the kept line's word, and dropped.
func TestRound2ReplayDropsDuplicateShiftedToTheBoundary(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			if stream == 0 && received == second {
				return speechtest.Messages(
					speechtest.Committed(speechtest.Word{Text: "Before.", Start: 0.2, End: 0.6}),
					`{"message_type":"quota_exceeded","error":"spent"}`,
				), false
			}

			return nil, false
		},
	}
	p.soniox = &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			if received == 2*second {
				return []string{speechtest.Tokens(true, true,
					speechtest.Token{Text: "Before.", Start: 600, End: 660, Speaker: "1"},
					speechtest.Token{Text: " After.", Start: 1500, End: 1900, Speaker: "1"})}, false
			}

			return nil, false
		},
	}
	svc := p.service(t)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(p.soniox.Streams()) == 1 }, 5*time.Second, 5*time.Millisecond)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) >= 2 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.Segment{
		{Start: 200 * time.Millisecond, End: 600 * time.Millisecond, Text: "Before."},
		{Start: 1500 * time.Millisecond, End: 1900 * time.Millisecond, Text: "After.", Speaker: "1"},
	}, v.said())
}
