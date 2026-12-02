package speech_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech/speechtest"
)

// A meeting recorded live follows the speech-to-text order, with ElevenLabs's realtime stream beside Soniox's
// (issue #1732). Stubs only: no key is real and nothing leaves the machine.

// providers are a speech service's two realtime fakes, and its settings.
type providers struct {
	soniox     *speechtest.Realtime
	elevenLabs *speechtest.ElevenLabsRealtime
	keys       []speech.Key
	settings   speech.Settings
}

func bothKeys() []speech.Key {
	return []speech.Key{
		{Provider: speech.ProviderSoniox, Name: "speech-soniox", Value: "sk-live"},
		{Provider: speech.ProviderElevenLabs, Name: "speech-elevenlabs", Value: "xi-live"},
	}
}

func elevenLabsFirst() speech.Settings {
	return speech.Settings{STT: []string{speech.ProviderElevenLabs, speech.ProviderSoniox}}
}

func (p *providers) service(t *testing.T) *speech.Service {
	t.Helper()

	if p.soniox == nil {
		p.soniox = &speechtest.Realtime{}
	}

	if p.elevenLabs == nil {
		p.elevenLabs = &speechtest.ElevenLabsRealtime{}
	}

	return speech.New(speech.Config{
		Keys:              func(context.Context) ([]speech.Key, error) { return p.keys, nil },
		Settings:          func(context.Context) (speech.Settings, error) { return p.settings, nil },
		SonioxRealtimeURL: p.soniox.Serve(t), ElevenLabsRealtimeURL: p.elevenLabs.Serve(t),
		LiveBackoff: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
	})
}

// openings keeps who heard a stream, each time one opened.
type openings struct {
	mu   sync.Mutex
	seen []string
}

func (o *openings) with(l speech.LiveListener) speech.LiveListener {
	l.Opened = func(provider, model string) {
		o.mu.Lock()
		defer o.mu.Unlock()

		o.seen = append(o.seen, provider+"/"+model)
	}

	return l
}

func (o *openings) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]string(nil), o.seen...)
}

// Scenario: ElevenLabs is first in the speech-to-text order. The track streams to its realtime API with the
// session's settings in the query; a partial transcript is the preview and no line; each commit's copy without
// timestamps is skipped and its words become one line, without a speaker, at the meeting's time; the end commits
// what was heard last, which is given. Soniox is not asked.
func TestElevenLabsFirstHearsALiveTrack(t *testing.T) {
	t.Parallel()

	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(_ int, _ url.Values, received int) ([]string, bool) {
			switch received {
			case len(tenth()):
				return []string{speechtest.Partial("Xin")}, false
			case 2 * len(tenth()):
				return speechtest.Messages(speechtest.Committed(
					speechtest.Word{Text: "Xin", Start: 0, End: 0.3},
					speechtest.Word{Text: "chào.", Start: 0.3, End: 0.6})), false
			}

			return nil, false
		},
		End: func(int) []string {
			return speechtest.Messages(speechtest.Committed(speechtest.Word{Text: "Tạm biệt.", Start: 0.7, End: 1}))
		},
	}
	svc := p.service(t)
	v, o := &voices{}, &openings{}

	terms := []string{"a-term-longer-than-twenty"}
	for i := range 60 {
		terms = append(terms, fmt.Sprintf("term%d", i))
	}

	live, err := svc.Live(t.Context(), speech.LiveRequest{
		Language: "vi", Speakers: true, Terms: terms, Offset: 2 * time.Second, After: -1,
	}, o.with(v.listener()))
	require.NoError(t, err)

	frames := [][]byte{tenth(), tenth(), tenth()}
	for i, f := range frames {
		f[0] = byte(i + 1)
		require.NoError(t, live.Append(f))
	}

	require.Eventually(t, func() bool { return len(v.said()) == 1 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.Segment{
		{Start: 2 * time.Second, End: 2600 * time.Millisecond, Text: "Xin chào."},
		{Start: 2700 * time.Millisecond, End: 3 * time.Second, Text: "Tạm biệt."},
	}, v.said(), "one line a commit, without a speaker")
	assert.Equal(t, spoken{"", "Xin"}, v.heard()[0], "the partial transcript is the preview")
	assert.Empty(t, v.errors())
	assert.Equal(t, []string{"elevenlabs/scribe_v2_realtime"}, o.all())
	assert.Equal(t, speech.ProviderElevenLabs, live.Provider())
	assert.Equal(t, speech.ElevenLabsRealtimeModel, live.Model())
	assert.Equal(t, []speech.LiveUsage{
		{Provider: speech.ProviderElevenLabs, Model: speech.ElevenLabsRealtimeModel, Audio: 300 * time.Millisecond},
	}, live.Usage())

	streams := p.elevenLabs.Streams()
	require.Len(t, streams, 1)

	s := streams[0]
	assert.Equal(t, "xi-live", s.Key)
	assert.Equal(t, "scribe_v2_realtime", s.Query.Get("model_id"))
	assert.Equal(t, "pcm_24000", s.Query.Get("audio_format"))
	assert.Equal(t, "vad", s.Query.Get("commit_strategy"))
	assert.Equal(t, "true", s.Query.Get("include_timestamps"))
	assert.Equal(t, "vi", s.Query.Get("language_code"))
	assert.NotContains(t, s.Query, "diarize", "scribe_v2_realtime tells no speakers")

	keyterms := s.Query["keyterms"]
	assert.Len(t, keyterms, 50, "at most 50 keyterms")
	assert.Equal(t, "term0", keyterms[0], "a term longer than 20 characters is left out")

	var want []byte
	for _, f := range frames {
		want = append(want, f...)
	}

	assert.Equal(t, want, s.Audio, "each frame reaches the provider, in order, as base64")
	assert.Equal(t, 1, s.Commits, "the end commits what was heard last")

	last := s.Chunks[len(s.Chunks)-1]
	assert.Equal(t, map[string]any{
		"message_type": "input_audio_chunk", "audio_base_64": "", "commit": true, "sample_rate": float64(24000),
	}, last)
	assert.Empty(t, p.soniox.Streams(), "Soniox is not asked")
}

// Scenario: the owner chose ElevenLabs's realtime model, and a meeting has no language: the stream asks that model,
// and no language_code.
func TestElevenLabsLiveAsksTheChosenModel(t *testing.T) {
	t.Parallel()

	set := elevenLabsFirst()
	set.LiveModels = map[string]string{speech.ProviderElevenLabs: "scribe_v3_live"}
	p := &providers{keys: bothKeys(), settings: set}
	svc := p.service(t)

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
	require.NoError(t, err)
	live.Finish(t.Context())

	q := p.elevenLabs.Streams()[0].Query
	assert.Equal(t, "scribe_v3_live", q.Get("model_id"))
	assert.NotContains(t, q, "language_code")
	assert.NotContains(t, q, "keyterms")
	assert.Equal(t, "scribe_v3_live", live.Model())
}

// Scenario: Soniox first in the order with both keys set: the track is Soniox's, as before, and ElevenLabs is not
// asked.
func TestSonioxFirstKeepsTheLiveTrackOnSoniox(t *testing.T) {
	t.Parallel()

	p := &providers{keys: bothKeys()}
	svc := p.service(t)

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
	require.NoError(t, err)
	live.Finish(t.Context())

	assert.Len(t, p.soniox.Streams(), 1)
	assert.Zero(t, p.elevenLabs.Connections())
	assert.Equal(t, speech.ProviderSoniox, live.Provider())
	assert.Equal(t, speech.SonioxRealtimeModel, live.Model())
}

// Scenario: ElevenLabs is first but cannot open the stream: its key is refused, out of credits, resting, or missing.
// The track opens on Soniox, the next in the order.
func TestElevenLabsUnableFallsToSoniox(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		status int
		keys   []speech.Key
		// rested opens a first track, whose refusal rests the key; the second does not ask ElevenLabs.
		rested bool
	}{
		{name: "refused", status: http.StatusUnauthorized},
		{name: "out of credits", status: http.StatusPaymentRequired},
		{name: "resting", status: http.StatusTooManyRequests, rested: true},
		{name: "missing", keys: bothKeys()[:1]},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
			if c.keys != nil {
				p.keys = c.keys
			}

			p.elevenLabs = &speechtest.ElevenLabsRealtime{Refuse: func(int) int { return c.status }}
			svc := p.service(t)

			if c.rested {
				first, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
				require.NoError(t, err)
				first.Close()
			}

			live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
			require.NoError(t, err)
			live.Finish(t.Context())

			assert.Equal(t, speech.ProviderSoniox, live.Provider())
			assert.Equal(t, speech.SonioxRealtimeModel, live.Model())

			switch {
			case c.keys != nil:
				assert.Zero(t, p.elevenLabs.Connections(), "no key, no stream")
			case c.rested:
				assert.Equal(t, 1, p.elevenLabs.Connections(), "a resting key is not asked")
			default:
				assert.Equal(t, 1, p.elevenLabs.Connections())
			}
		})
	}
}

// Scenario: no provider can open the stream: the error is today's, every provider's failure in it.
func TestNoProviderAbleEndsWithTodaysError(t *testing.T) {
	t.Parallel()

	// Both refuse their key.
	svc := speech.New(speech.Config{
		Keys:              func(context.Context) ([]speech.Key, error) { return bothKeys(), nil },
		Settings:          func(context.Context) (speech.Settings, error) { return elevenLabsFirst(), nil },
		SonioxRealtimeURL: refusing(t, http.StatusUnauthorized), ElevenLabsRealtimeURL: refusing(t, http.StatusUnauthorized),
	})

	_, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, speech.LiveListener{})
	require.ErrorIs(t, err, speech.ErrFailed)
	assert.Contains(t, err.Error(), "elevenlabs")
	assert.Contains(t, err.Error(), "soniox")

	// With no key at all, it says where to add one, as before.
	_, err = speech.New(speech.Config{}).Live(t.Context(), speech.LiveRequest{}, speech.LiveListener{})
	require.ErrorIs(t, err, speech.ErrUnavailable)
}

// refusing is a WebSocket address whose handshake is refused with status.
func refusing(t *testing.T, status int) string {
	t.Helper()

	fake := &speechtest.ElevenLabsRealtime{Refuse: func(int) int { return status }}

	return fake.Serve(t)
}

// Scenario: ElevenLabs's stream breaks after a line was kept. The new stream asks ElevenLabs first again, the last
// five seconds are replayed into it, and the line it hears again is not kept twice; its new line is at the meeting's
// time.
func TestADroppedElevenLabsStreamReopensWithoutALineTwice(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			switch {
			case stream == 0 && received == 2*second:
				return speechtest.Messages(speechtest.Committed(
					speechtest.Word{Text: "First", Start: 0.5, End: 1}, speechtest.Word{Text: "line.", Start: 1, End: 1.5},
				)), true
			case stream == 1 && received == 3*second:
				return speechtest.Messages(speechtest.Committed(
					speechtest.Word{Text: "First", Start: 0.5, End: 1}, speechtest.Word{Text: "line.", Start: 1, End: 1.5},
					speechtest.Word{Text: "Second", Start: 2.2, End: 2.5},
					speechtest.Word{Text: "line.", Start: 2.5, End: 2.9},
				)), false
			}

			return nil, false
		},
	}
	svc := p.service(t)
	v, o := &voices{}, &openings{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{Offset: 10 * time.Second, After: -1}, o.with(v.listener()))
	require.NoError(t, err)

	for range 20 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(p.elevenLabs.Streams()) == 2 }, 5*time.Second, 5*time.Millisecond)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) == 2 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.Segment{
		{Start: 10500 * time.Millisecond, End: 11500 * time.Millisecond, Text: "First line."},
		{Start: 12200 * time.Millisecond, End: 12900 * time.Millisecond, Text: "Second line."},
	}, v.said(), "the replayed line is not kept twice, and the new stream's times are the meeting's")
	assert.Len(t, p.elevenLabs.Streams()[1].Audio, 3*second, "two seconds replayed, then the new audio")
	assert.Empty(t, p.soniox.Streams(), "the provider it was using is asked first")
	assert.Equal(t, []string{"elevenlabs/scribe_v2_realtime", "elevenlabs/scribe_v2_realtime"}, o.all())
	assert.Empty(t, v.errors())
}

// Scenario: ElevenLabs says mid-stream that its quota is spent. Its key rests, the new stream goes to Soniox, the
// next in the order, with the audio replayed, which is counted on Soniox.
func TestAnElevenLabsStreamOutOfCreditsGoesOnOnSoniox(t *testing.T) {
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
					speechtest.Token{Text: "Before.", Start: 200, End: 600, Speaker: "1"},
					speechtest.Token{Text: " After.", Start: 1500, End: 1900, Speaker: "1"})}, false
			}

			return nil, false
		},
	}
	svc := p.service(t)
	v, o := &voices{}, &openings{}

	live, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, o.with(v.listener()))
	require.NoError(t, err)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(p.soniox.Streams()) == 1 }, 5*time.Second, 5*time.Millisecond)

	for range 10 {
		require.NoError(t, live.Append(tenth()))
	}

	require.Eventually(t, func() bool { return len(v.said()) == 2 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []speech.Segment{
		{Start: 200 * time.Millisecond, End: 600 * time.Millisecond, Text: "Before."},
		{Start: 1500 * time.Millisecond, End: 1900 * time.Millisecond, Text: "After.", Speaker: "1"},
	}, v.said(), "no line twice across providers")
	assert.Equal(t, []string{"elevenlabs/scribe_v2_realtime", "soniox/stt-rt-v6"}, o.all())
	assert.Equal(t, speech.ProviderSoniox, live.Provider())
	assert.Len(t, p.elevenLabs.Streams(), 1, "the key out of credits rests")
	assert.Equal(t, []speech.LiveUsage{
		{Provider: speech.ProviderElevenLabs, Model: speech.ElevenLabsRealtimeModel},
		{Provider: speech.ProviderSoniox, Model: speech.SonioxRealtimeModel, Audio: 2 * time.Second},
	}, live.Usage(), "the replayed second is Soniox's, which heard it again (the review of #1733, finding 4)")
	assert.Empty(t, v.errors())

	// The key rests as any refusal of its credits does: the next track does not ask it.
	again, err := svc.Live(t.Context(), speech.LiveRequest{After: -1}, (&voices{}).listener())
	require.NoError(t, err)
	again.Close()
	assert.Equal(t, 1, p.elevenLabs.Connections())
	assert.Equal(t, speech.ProviderSoniox, again.Provider())
}
