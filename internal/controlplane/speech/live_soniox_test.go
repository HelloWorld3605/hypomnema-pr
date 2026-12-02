package speech_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech/speechtest"
)

// These tests pin today's Soniox stream of a meeting recorded live (issue #1732: they pass on main before the
// realtime stream is split by provider, and after it unchanged): what is sent, what becomes a line or the preview,
// the speakers, and a broken stream's new one.

// spoken is a preview with its speaker.
type spoken struct{ speaker, text string }

// voices keeps what a stream told its listener, the previews with their speakers.
type voices struct {
	mu       sync.Mutex
	segments []speech.Segment
	previews []spoken
	failed   []error
}

func (v *voices) listener() speech.LiveListener {
	return speech.LiveListener{
		Preview: func(speaker, text string) {
			v.mu.Lock()
			defer v.mu.Unlock()

			v.previews = append(v.previews, spoken{speaker, text})
		},
		Segment: func(s speech.Segment) {
			v.mu.Lock()
			defer v.mu.Unlock()

			v.segments = append(v.segments, s)
		},
		Failed: func(err error) {
			v.mu.Lock()
			defer v.mu.Unlock()

			v.failed = append(v.failed, err)
		},
	}
}

func (v *voices) said() []speech.Segment {
	v.mu.Lock()
	defer v.mu.Unlock()

	return append([]speech.Segment(nil), v.segments...)
}

func (v *voices) heard() []spoken {
	v.mu.Lock()
	defer v.mu.Unlock()

	return append([]spoken(nil), v.previews...)
}

func (v *voices) errors() []error {
	v.mu.Lock()
	defer v.mu.Unlock()

	return append([]error(nil), v.failed...)
}

// Scenario: a track that asks no speakers, no language and no words: the stream opens on the URL as it is named, with
// the key as a bearer token, and its start request is exactly today's, nothing more.
func TestSonioxLiveStartIsTodays(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{}
	svc := liveService(fake.Serve(t), nil)

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
	require.NoError(t, err)

	live.Finish(t.Context())

	streams := fake.Streams()
	require.Len(t, streams, 1)

	got, err := json.Marshal(streams[0].Start)
	require.NoError(t, err)
	assert.JSONEq(t, `{"model":"stt-rt-v6","audio_format":"pcm_s16le","sample_rate":24000,"num_channels":1,
		"enable_endpoint_detection":true,"enable_speaker_diarization":false}`, string(got))
	assert.Equal(t, "/", streams[0].URL, "the URL as it is named, without a query")
	assert.Equal(t, "Bearer sk-live", streams[0].Auth)
	assert.Equal(t, speech.ProviderSoniox, live.Provider())
	assert.Equal(t, "stt-rt-v6", live.Model())

	// A language is a strict hint.
	fake = &speechtest.Realtime{}
	svc = liveService(fake.Serve(t), nil)

	live, err = svc.Live(t.Context(), speech.LiveRequest{Language: "en", After: -1}, (&voices{}).listener())
	require.NoError(t, err)

	live.Finish(t.Context())

	start := fake.Streams()[0].Start
	assert.Equal(t, []any{"en"}, start["language_hints"])
	assert.Equal(t, true, start["language_hints_strict"])
}

// Scenario: two voices and an unlabelled token. A line is cut where the speaker changes; the preview is the line
// being built and the words not yet final, said by its speaker; a token without a speaker is speaker 1; <fin> is no
// word; the line being built is given at the end.
func TestSonioxLiveSpeakersCutLinesAndThePreviewFollows(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			switch received {
			case len(tenth()):
				final := speechtest.Tokens(true, false,
					speechtest.Token{Text: "Hi.", Start: 0, End: 300, Speaker: "1"},
					speechtest.Token{Text: " Yes", Start: 400, End: 600, Speaker: "2"})
				pending := speechtest.Tokens(false, false,
					speechtest.Token{Text: " sure", Start: 600, End: 800, Speaker: "2"})

				return []string{mergeTokens(t, final, pending)}, false
			case 2 * len(tenth()):
				return []string{mergeTokens(t, `{"tokens":[{"text":"<fin>","is_final":true}]}`,
					speechtest.Tokens(true, false, speechtest.Token{Text: " ok", Start: 900, End: 1000}))}, false
			}

			return nil, false
		},
	}
	svc := liveService(fake.Serve(t), nil)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{Speakers: true, After: -1}, v.listener())
	require.NoError(t, err)

	require.NoError(t, live.Append(tenth()))
	require.Eventually(t, func() bool { return len(v.heard()) == 1 }, 5*time.Second, 5*time.Millisecond)
	require.NoError(t, live.Append(tenth()))
	require.Eventually(t, func() bool { return len(v.heard()) == 2 }, 5*time.Second, 5*time.Millisecond)

	live.Finish(t.Context())

	assert.Equal(t, []spoken{{"2", "Yes sure"}, {"1", "ok"}}, v.heard()[:2])
	assert.Equal(t, []speech.Segment{
		{Start: 0, End: 300 * time.Millisecond, Text: "Hi.", Speaker: "1"},
		{Start: 400 * time.Millisecond, End: 600 * time.Millisecond, Text: "Yes", Speaker: "2"},
		{Start: 900 * time.Millisecond, End: 1000 * time.Millisecond, Text: "ok", Speaker: "1"},
	}, v.said())
	assert.Empty(t, v.errors())
}

// Scenario: the provider answers an error: the stream is broken, the preview is cleared and a new stream is opened,
// with no failure told.
func TestSonioxLiveErrorOpensANewStream(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(stream int, _ map[string]any, received int) ([]string, bool) {
			if stream == 0 && received == len(tenth()) {
				return []string{`{"error_code":503,"error_type":"unavailable","error_message":"try later"}`}, false
			}

			return nil, false
		},
	}
	svc := liveService(fake.Serve(t), nil)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)

	require.NoError(t, live.Append(tenth()))
	require.Eventually(t, func() bool { return len(fake.Streams()) == 2 }, 5*time.Second, 5*time.Millisecond)

	live.Finish(t.Context())

	assert.Contains(t, v.heard(), spoken{"", ""}, "the preview is cleared")
	assert.Empty(t, v.errors())
	assert.Equal(t, speech.ProviderSoniox, live.Provider())
}

// Scenario: every new stream breaks too: once the waits are spent, the failure is told, as speech.ErrFailed.
func TestSonioxLiveGivesUpOnceTheWaitsAreSpent(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(int, map[string]any, int) ([]string, bool) { return nil, true },
	}
	svc := liveService(fake.Serve(t), nil)
	v := &voices{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, v.listener())
	require.NoError(t, err)
	t.Cleanup(live.Close)

	require.NoError(t, live.Append(tenth()))
	require.Eventually(t, func() bool { return len(v.errors()) == 1 }, 5*time.Second, 5*time.Millisecond)

	require.ErrorIs(t, v.errors()[0], speech.ErrFailed)
	assert.Len(t, fake.Streams(), 2, "the first stream and the one wait's")
}

// The waits before each new stream are MemoryOS's: 2, 5, 10, 20 and 30 seconds.
func TestSonioxLiveWaitsAreTodays(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []time.Duration{
		2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second,
	}, speech.LiveBackoffDefault())
}

// mergeTokens is one Soniox message with the tokens of several.
func mergeTokens(t *testing.T, messages ...string) string {
	t.Helper()

	var all []any

	for _, m := range messages {
		var one struct {
			Tokens []any `json:"tokens"`
		}

		require.NoError(t, json.Unmarshal([]byte(m), &one))

		all = append(all, one.Tokens...)
	}

	body, err := json.Marshal(map[string]any{"tokens": all})
	require.NoError(t, err)

	return string(body)
}
