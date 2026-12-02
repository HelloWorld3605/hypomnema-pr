// Package speech turns speech into text and text into speech for every agent
// (issue #694): the model gateway serves it on /v1/audio/transcriptions,
// /v1/audio/speech and /v1/audio/voices, and a Bot and the owner reach it
// through `hypomnema audio transcribe|speak`. It holds no key and stores
// nothing itself: the caller's wiring gives it the providers' keys from the
// vault and what the owner set, and records each call on a gateway key.
//
// What it does is learned from the gateways that have it:
//
//   - the providers are Soniox, then ElevenLabs (owner, 2026-11-17), each
//     with the owner's keys, as OmniRoute's audioRegistry.ts lists them by
//     kind (open-sse/config/audioRegistry.ts:203, 465);
//   - speech-to-text and text-to-speech each ask the providers that are on
//     in the owner's order for that kind, and the first that answers wins;
//     the answer says why those before it did not, as the gateway's images
//     (modelgateway/images.go) and web search (websearch/websearch.go) do;
//   - a provider's keys are vault secrets, several per provider, taken least
//     recently used first, each resting on its own after a refusal
//     (pool.go, rest.go), as web search's keys do (websearch/pool.go, issue
//     #393);
//   - Soniox's job-based transcription is one blocking call that uploads,
//     creates the job, polls every 5 seconds up to 30 minutes, reads the
//     transcript, then deletes the job and the file (soniox.go): LiteLLM
//     llms/soniox/audio_transcription/handler.py and MemoryOS
//     voice/SonioxAsync.java, polled as soniox-python's wait polls
//     (api/async_stt.py:229-246; issue #1285, row 7);
//   - a transcript is cut into segments at a speaker change, a pause over
//     800 ms or 400 characters, as MemoryOS SonioxAsync.group does
//     (transcript.go).
package speech

import (
	"bytes"
	"cmp"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The providers.
const (
	ProviderSoniox     = "soniox"
	ProviderElevenLabs = "elevenlabs"
)

// Providers are the providers in their default order, for speech-to-text and
// text-to-speech alike (owner, 2026-11-17: Soniox, then ElevenLabs).
func Providers() []string { return []string{ProviderSoniox, ProviderElevenLabs} }

// The kinds of request.
const (
	KindSTT = "stt"
	KindTTS = "tts"
	// KindLive is speech-to-text of a meeting recorded live, streamed (live.go; issue #1732): it asks the providers
	// in the speech-to-text order and has its own model.
	KindLive = "live"
)

// Kinds are both kinds that have an order, in the order shown.
func Kinds() []string { return []string{KindSTT, KindTTS} }

// ModelKinds are the kinds a model is chosen for: each kind, and the realtime model of a meeting recorded live.
func ModelKinds() []string { return []string{KindSTT, KindTTS, KindLive} }

// The model each provider is asked with for each kind by default (issue #694):
// Soniox's newest async transcription and its TTS (docs.soniox.com /stt/models:
// v5 is removed on 2026-12-15, issue #1285, row 1; /tts/models), ElevenLabs's Scribe (9router-go
// internal/providers/registry_models.go:139) and Eleven v4 (issue #1283, row
// 1: ElevenLabs's models page and its 2026-11-02 changelog; multilingual v2,
// the default before, does not cover Vietnamese). ElevenLabs's text-to-speech
// model is the owner's to choose (Settings.Models), as LiveKit, pipecat,
// openclaw and open-webui make it a setting; so are Soniox's text-to-speech and
// transcription models (Settings.STTModels; issue #1285, row 1).
const (
	SonioxSTTModel     = "stt-async-v6"
	SonioxTTSModel     = "tts-rt-v2"
	ElevenLabsSTTModel = "scribe_v2"
	ElevenLabsTTSModel = "eleven_v4"
)

// Model is the model a provider is asked with for a kind by default.
func Model(provider, kind string) string {
	switch {
	case provider == ProviderSoniox && kind == KindLive:
		return SonioxRealtimeModel
	case kind == KindLive:
		return ElevenLabsRealtimeModel
	case provider == ProviderSoniox && kind == KindSTT:
		return SonioxSTTModel
	case provider == ProviderSoniox:
		return SonioxTTSModel
	case kind == KindSTT:
		return ElevenLabsSTTModel
	default:
		return ElevenLabsTTSModel
	}
}

const (
	// MaxAudioBytes bounds a recording: 9router-go's body cap for its media
	// routes (internal/middleware/max_body.go:18-23).
	MaxAudioBytes = 128 << 20
	// MaxInputCharacters bounds what is spoken: OpenAI's /v1/audio/speech
	// takes at most 4,096 characters, the shape the route speaks.
	MaxInputCharacters = 4096

	// transcriptionBudget bounds a transcription: Soniox's job is polled up
	// to 30 minutes (LiteLLM's SONIOX_DEFAULT_MAX_POLL_ATTEMPTS of 1 s), and
	// the upload and transcript take their own time.
	transcriptionBudget = 35 * time.Minute
	// speechTimeout bounds one provider's spoken answer: Soniox's, or one attempt of ElevenLabs's.
	speechTimeout = 2 * time.Minute
	// maxSpeechAnswer bounds the audio a provider sends back.
	maxSpeechAnswer = 64 << 20
	// maxTranscriptAnswer bounds a transcript's JSON: MemoryOS's
	// MAX_RECORDING_BYTES for five hours' tokens.
	maxTranscriptAnswer = 64 << 20
	// maxSmallAnswer bounds a status, an id or a voices list.
	maxSmallAnswer = 8 << 20
)

// Errors callers match with errors.Is.
var (
	// ErrInvalid: the request is not one that can be asked.
	ErrInvalid = errors.New("invalid request")
	// ErrUnavailable: no provider is on with a key for this kind.
	ErrUnavailable = errors.New("no speech provider is set up")
	// ErrFailed: every provider asked failed; the error says why each did.
	ErrFailed = errors.New("no speech provider answered")
)

// RestingError says every provider the call could use rests, and when the
// first is free again.
type RestingError struct{ Until time.Time }

func (e *RestingError) Error() string {
	return "every speech provider is resting; try again after " + e.Until.UTC().Format(time.RFC3339)
}

// Failure is why a provider did not answer.
type Failure struct {
	Provider string
	Model    string
	Reason   string
}

// FailedError is a request no provider answered: each one's reason, and the
// last one asked.
type FailedError struct {
	Failures []Failure
}

func (e *FailedError) Error() string { return ErrFailed.Error() + ": " + failureText(e.Failures) }

func (e *FailedError) Unwrap() error { return ErrFailed }

func failureText(failures []Failure) string {
	if len(failures) == 0 {
		return "none could be asked"
	}

	parts := make([]string, 0, len(failures))
	for _, f := range failures {
		parts = append(parts, f.Provider+" ("+f.Reason+")")
	}

	return strings.Join(parts, "; ")
}

// Key is one of the owner's API keys for a provider, as the vault holds it.
type Key struct {
	Provider string
	// Name is the vault secret's name (KeyName); it names the key everywhere.
	Name  string
	Value string
}

// Settings are what the owner set on Settings → Gateway → Audio.
type Settings struct {
	// Off are the providers switched off: they are neither asked nor may be named.
	Off []string
	// STT and TTS are the owner's order for each kind; a provider left out
	// comes after, in the default order. Empty: the default order.
	STT []string
	TTS []string
	// Voices are the voice each provider speaks a video with when none is asked (issue #818, row 5); a
	// provider not named speaks with its own default.
	Voices map[string]string
	// Models are the text-to-speech model each provider speaks with, as the owner chose it from the provider's list
	// (issue #1283, row 1; issue #1285, row 1); a provider not named speaks with its default (Model).
	Models map[string]string
	// STTModels are the transcription model each provider hears with, as the owner chose it (issue #1285, row 1);
	// a provider not named hears with its default.
	STTModels map[string]string
	// LiveModels are the realtime model each provider streams a meeting recorded live to, as the owner chose it
	// (issue #1732); a provider not named streams to its default.
	LiveModels map[string]string
}

// Model is the model a provider is asked with for a kind: the owner's choice, else the default.
func (set Settings) Model(provider, kind string) string {
	chosen := set.Models

	switch kind {
	case KindSTT:
		chosen = set.STTModels
	case KindLive:
		chosen = set.LiveModels
	}

	if m := chosen[provider]; m != "" {
		return m
	}

	return Model(provider, kind)
}

// Order is the providers in the owner's order for a kind; a meeting recorded live asks them in the speech-to-text
// order (issue #1732: no order of its own).
func (set Settings) Order(kind string) []string {
	asked := set.STT
	if kind == KindTTS {
		asked = set.TTS
	}

	var out []string

	for _, p := range append(slices.Clone(asked), Providers()...) {
		if slices.Contains(Providers(), p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}

	return out
}

// Config is what the Service needs; the zero value has no key and asks no one.
type Config struct {
	// Keys gives the owner's keys, read at each call so that a key the owner
	// adds is used at once. nil: no key.
	Keys func(ctx context.Context) ([]Key, error)
	// Settings gives what the owner set, read at each call. nil: every
	// provider on, in the default order.
	Settings func(ctx context.Context) (Settings, error)
	// The providers' hosts; empty: theirs. Tests name their own.
	SonioxURL     string
	SonioxTTSURL  string
	ElevenLabsURL string
	// SonioxTTSWebSocketURL is Soniox's TTS WebSocket, which gives the characters' times (soniox_tts.go); empty:
	// theirs.
	SonioxTTSWebSocketURL string
	// SonioxRealtimeURL is Soniox's realtime WebSocket (live_soniox.go); empty: theirs.
	SonioxRealtimeURL string
	// ElevenLabsRealtimeURL is ElevenLabs's realtime WebSocket (live_elevenlabs.go); empty: theirs.
	ElevenLabsRealtimeURL string
	// LiveBackoff are the waits before each new realtime stream after a failure; nil: 2, 5, 10, 20, 30 seconds.
	LiveBackoff []time.Duration
	// PollInterval is how often a Soniox job is asked after; zero: every 5
	// seconds (soniox-python's wait, api/async_stt.py:229; issue #1285, row 7).
	PollInterval time.Duration
	// PollFor bounds the polling of one job; zero: 30 minutes (LiteLLM's
	// SONIOX_DEFAULT_MAX_POLL_ATTEMPTS of 1 s).
	PollFor time.Duration
	// Wait is how a retry waits (retry.go), and a Soniox request for a place (limit.go); nil: a timer that stops
	// with the context.
	Wait func(ctx context.Context, d time.Duration) error
	// Now is the clock rests read; nil: the wall clock.
	Now    func() time.Time
	Logger *slog.Logger
}

// The providers' own hosts: Soniox's REST API (LiteLLM's SONIOX_API_BASE with
// /v1, MemoryOS's base URL), its TTS host (OmniRoute audioRegistry.ts:466),
// and ElevenLabs's API (Bifrost, 9router-go, LiteLLM's TTS_BASE_URL).
const (
	sonioxURL         = "https://api.soniox.com/v1"
	sonioxTTSURL      = "https://tts-rt.soniox.com/tts"
	sonioxRealtimeURL = "wss://stt-rt.soniox.com/transcribe-websocket"
	// sonioxTTSWebSocketURL is docs.soniox.com /api-reference/tts/websocket-api's endpoint.
	sonioxTTSWebSocketURL = "wss://tts-rt.soniox.com/tts-websocket"
	elevenLabsURL         = "https://api.elevenlabs.io"
	// elevenLabsRealtimeURL is elevenlabs-python's realtime URL (realtime/scribe.py, v1/speech-to-text/realtime).
	elevenLabsRealtimeURL = "wss://api.elevenlabs.io/v1/speech-to-text/realtime"

	pollEvery = 5 * time.Second
	pollFor   = 30 * time.Minute
)

// Service asks the speech providers.
type Service struct {
	cfg    Config
	client *http.Client
	now    func() time.Time

	mu      sync.Mutex
	resting map[string]rest
	// lastUsed is when each key was last asked, for least recently used first.
	lastUsed map[string]time.Time
	voices   map[string]voicesRead
	models   map[string]modelsRead
	// sonioxModels are each key's Soniox catalog of TTS models, kept a day; limits each key's Soniox TTS limiter.
	sonioxModels map[string]sonioxModelsRead
	limits       map[string]*limiter
}

// New returns a Service.
func New(cfg Config) *Service {
	for _, d := range []struct {
		field *string
		value string
	}{
		{&cfg.SonioxURL, sonioxURL}, {&cfg.SonioxTTSURL, sonioxTTSURL}, {&cfg.ElevenLabsURL, elevenLabsURL},
		{&cfg.SonioxRealtimeURL, sonioxRealtimeURL}, {&cfg.SonioxTTSWebSocketURL, sonioxTTSWebSocketURL},
		{&cfg.ElevenLabsRealtimeURL, elevenLabsRealtimeURL},
	} {
		if *d.field == "" {
			*d.field = d.value
		}

		*d.field = strings.TrimRight(*d.field, "/")
	}

	if cfg.PollInterval <= 0 {
		cfg.PollInterval = pollEvery
	}

	if cfg.PollFor <= 0 {
		cfg.PollFor = pollFor
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Wait == nil {
		cfg.Wait = wait
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	//nolint:forcetypeassert // the standard library's own type
	transport := http.DefaultTransport.(*http.Transport).Clone()

	return &Service{
		cfg: cfg, client: &http.Client{Transport: transport}, now: now,
		resting: map[string]rest{}, lastUsed: map[string]time.Time{}, voices: map[string]voicesRead{},
		models: map[string]modelsRead{}, sonioxModels: map[string]sonioxModelsRead{}, limits: map[string]*limiter{},
	}
}

// Audio is a recording to transcribe: Open gives its bytes from the start,
// again for each provider asked.
type Audio struct {
	Name string
	MIME string
	Size int64
	Open func() (io.ReadCloser, error)
}

// RecordingOf is a recording held whole, as the service reads one: its type read from its bytes when none is given,
// and "recording" its name when it has none.
func RecordingOf(data []byte, name, mime string) Audio {
	if mime == "" {
		mime = http.DetectContentType(data)
	}

	if name == "" {
		name = "recording"
	}

	return Audio{
		Name: name, MIME: mime, Size: int64(len(data)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
	}
}

// TranscribeRequest is a recording and how it is to be heard.
type TranscribeRequest struct {
	Audio Audio
	// Language is an ISO-639-1 hint, such as vi; empty: the provider finds it.
	Language string
	// Speakers asks who spoke when.
	Speakers bool
	// Terms are words to hear right, such as names and jargon. Soniox is given them as its job's context.terms, as
	// MemoryOS (voice/SonioxAsync.java:82) and LiteLLM (llms/soniox/audio_transcription/transformation.py, the
	// context parameter) send them; ElevenLabs is not, as no reference sends it any.
	Terms []string
	// Provider asks only this provider; empty: the first that answers.
	Provider string
}

// Segment is a stretch of the transcript one speaker said.
type Segment struct {
	Start, End time.Duration
	Text       string
	// Speaker is the provider's label for who said it; empty when speakers were not asked.
	Speaker string
}

// Word is one word said, with when.
type Word struct {
	Word       string
	Start, End time.Duration
	Speaker    string
}

// Transcript is what was said, and who answered.
type Transcript struct {
	Text     string
	Language string
	Duration time.Duration
	Segments []Segment
	Words    []Word
	Provider string
	Model    string
	// Errors are the providers asked before Provider answered, and why each did not.
	Errors []Failure
}

// SpeakRequest is text to speak and how.
type SpeakRequest struct {
	Input string
	Voice string
	// Format is mp3, wav, pcm or opus; empty: mp3.
	Format string
	// Speed is the voice's speed: Soniox's from 0.7 to 1.3 (issue #1285, row 3), ElevenLabs's within its model's
	// range (elevenLabsSpeed); zero: the provider's default.
	Speed float64
	// ReduceSilence asks Soniox to shorten the pauses between words; it is sent only to a model that supports it
	// (issue #1285, row 3).
	ReduceSilence bool
	// Reference names the request in the provider's usage logs (Soniox's client_reference_id); empty: a new id.
	Reference string
	// Language is the text's language as an ISO-639-1 code. Soniox speaks it, en when empty (OmniRoute's default);
	// ElevenLabs is sent it as language_code when its model covers it, else not, with a warning (issue #1283, row 2).
	Language string
	Provider string
	// Model is the model Provider is asked with; empty: the owner's choice, or the default. It is given only with
	// Provider: a video names the model its clips are kept by (issue #1283).
	Model string
	// Timings asks for when each word is spoken: ElevenLabs answers its alignment (/with-timestamps), from which
	// Speech.Words are built (issue #1283, row 3); Soniox speaks over its WebSocket with return_timestamps (issue
	// #1285, row 2).
	Timings bool
	// Pinned asks Provider alone, even when the owner turned it off since, and reads no settings: a video revision
	// made again with the voice it was spoken with (issue #908, row 4).
	Pinned bool
}

// KindOf is the kind of a call a provider was asked with a model: speech-to-text for a transcription model,
// text-to-speech for any other. Soniox names its transcription models stt-… and its speech models tts-…
// (docs.soniox.com /stt/models, /tts/models), so a former model, such as stt-async-v5, still counts as what it
// was; ElevenLabs's transcription models are its Scribe.
func KindOf(provider, model string) string {
	switch {
	case model == Model(provider, KindSTT),
		provider == ProviderSoniox && strings.HasPrefix(model, "stt-"),
		provider == ProviderElevenLabs && strings.HasPrefix(model, "scribe"):
		return KindSTT
	}

	return KindTTS
}

// Formats are the audio formats speech is made in, OpenAI's.
func Formats() []string { return []string{"mp3", "wav", "pcm", "opus"} }

// Speech is spoken audio, and who made it.
type Speech struct {
	Audio      []byte
	Format     string
	MIME       string
	Characters int
	Provider   string
	Model      string
	Errors     []Failure
	// Words are the words spoken with their times, built from the provider's alignment when Timings was asked and it
	// sent one (alignment.go); nil otherwise.
	Words []Word
}

// mimeOf is the content type of a format, as OmniRoute's speech handler
// answers it (audioSpeech.ts:353) and OpenAI's PCM, raw samples.
func mimeOf(format string) string {
	switch format {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}

// Transcribe asks the providers that are on, in the owner's order for
// speech-to-text, until one answers.
func (s *Service) Transcribe(ctx context.Context, req TranscribeRequest) (Transcript, error) {
	if req.Audio.Open == nil || req.Audio.Size <= 0 {
		return Transcript{}, fmt.Errorf("%w: a transcription needs a recording", ErrInvalid)
	}

	if req.Audio.Size > MaxAudioBytes {
		return Transcript{}, fmt.Errorf("%w: the recording is larger than %d MiB", ErrInvalid, MaxAudioBytes>>20)
	}

	ctx, cancel := context.WithTimeout(ctx, transcriptionBudget)
	defer cancel()

	var out Transcript

	err := s.each(ctx, KindSTT, req.Provider, "", false, func(ctx context.Context, r route) error {
		var (
			t   Transcript
			err error
		)

		if r.key.Provider == ProviderSoniox {
			t, err = s.sonioxTranscribe(ctx, r, req)
			err = sonioxError(err)
		} else {
			t, err = s.elevenLabsTranscribe(ctx, r.key, req)
		}

		out = t

		return err
	}, func(provider, model string, failures []Failure) {
		out.Provider, out.Model, out.Errors = provider, model, failures
	})

	return out, err
}

// Speak asks the providers that are on, in the owner's order for
// text-to-speech, until one answers.
func (s *Service) Speak(ctx context.Context, req SpeakRequest) (Speech, error) {
	req.Format = strings.ToLower(strings.TrimSpace(req.Format))
	if req.Format == "" {
		req.Format = "mp3"
	}

	characters := len([]rune(req.Input))

	switch {
	case strings.TrimSpace(req.Input) == "":
		return Speech{}, fmt.Errorf("%w: speech needs an input", ErrInvalid)
	case characters > MaxInputCharacters:
		return Speech{}, fmt.Errorf("%w: the input is longer than %d characters", ErrInvalid, MaxInputCharacters)
	case !slices.Contains(Formats(), req.Format):
		return Speech{}, fmt.Errorf("%w: the format is one of %s", ErrInvalid, strings.Join(Formats(), ", "))
	case req.Speed < 0:
		return Speech{}, fmt.Errorf("%w: the speed is positive", ErrInvalid)
	case req.Model != "" && req.Provider == "":
		return Speech{}, fmt.Errorf("%w: a model is named with its provider", ErrInvalid)
	}

	if req.Reference == "" {
		req.Reference = newReference()
	}

	var out Speech

	err := s.each(ctx, KindTTS, req.Provider, req.Model, req.Pinned, func(ctx context.Context, r route) error {
		var (
			audio []byte
			words []Word
			err   error
		)

		// Each attempt of either provider has its own speechTimeout, the waits between them apart (retry.go), as the
		// SDK's timeout is a request's and its retries wait outside it.
		if r.key.Provider == ProviderSoniox {
			audio, words, err = s.sonioxSpeak(ctx, r, req)
			err = sonioxError(err)
		} else {
			audio, words, err = s.elevenLabsSpeak(ctx, r.key, r.model, req)
		}

		if err == nil && len(audio) == 0 {
			err = errors.New("it sent no audio")
		}

		out = Speech{
			Audio: audio, Format: req.Format, MIME: mimeOf(req.Format), Characters: characters, Words: words,
		}

		return err
	}, func(provider, model string, failures []Failure) {
		out.Provider, out.Model, out.Errors = provider, model, failures
	})

	return out, err
}

// settings reads what the owner set.
func (s *Service) settings(ctx context.Context) (Settings, error) {
	if s.cfg.Settings == nil {
		return Settings{}, nil
	}

	set, err := s.cfg.Settings(ctx)
	if err != nil {
		return Settings{}, fmt.Errorf("reading the audio settings: %w", err)
	}

	return set, nil
}

// route is one of a provider's keys, as a call asks it, and the model it is asked with.
type route struct {
	id    string
	key   Key
	model string
}

func keyRoute(k Key) route { return route{id: "key:" + k.Name, key: k} }

// newReference is a new id for a request in a provider's usage logs.
func newReference() string {
	var b [8]byte

	_, _ = crand.Read(b[:])

	return "hypomnema-" + hex.EncodeToString(b[:])
}

// each asks the routes of a kind in turn, each provider's keys least recently
// used first, until one answers: a key's own refusal (a limit, no credits, a
// refused key) rests the key and asks the provider's next key; any other
// failure goes to the next provider, as web search does (websearch.go,
// search). answered is told who answered after whose failures. A pinned call asks its provider alone and reads
// no settings. model is the model the named provider is asked with; empty: the owner's choice, or the default.
func (s *Service) each(ctx context.Context, kind, provider, asked string, pinned bool,
	ask func(ctx context.Context, r route) error, answered func(provider, model string, failures []Failure),
) error {
	return s.eachFrom(ctx, kind, provider, asked, pinned, "", ask, answered)
}

// eachFrom is each with the provider first asked before the others, which follow in the owner's order: a live
// stream that broke asks the provider it was using again first, then the next one (issue #1732).
func (s *Service) eachFrom(ctx context.Context, kind, provider, asked string, pinned bool, first string,
	ask func(ctx context.Context, r route) error, answered func(provider, model string, failures []Failure),
) error {
	provider = strings.ToLower(strings.TrimSpace(provider))

	switch {
	case provider != "" && !slices.Contains(Providers(), provider):
		return fmt.Errorf("%w: the provider is one of %s", ErrInvalid, strings.Join(Providers(), ", "))
	case pinned && provider == "":
		return fmt.Errorf("%w: a pinned call names its provider", ErrInvalid)
	}

	set, order := Settings{}, []string{provider}

	if !pinned {
		var err error
		if set, err = s.settings(ctx); err != nil {
			return err
		}

		if provider != "" && slices.Contains(set.Off, provider) {
			return fmt.Errorf("%w: %s is turned off on this control plane", ErrInvalid, provider)
		}

		order = set.Order(kind)
		if first != "" && slices.Contains(order, first) {
			order = append([]string{first}, slices.DeleteFunc(order, func(p string) bool { return p == first })...)
		}
	}

	keys, err := s.keys(ctx)
	if err != nil {
		return err
	}

	var (
		failures  []Failure
		tried     bool
		firstFree time.Time
		keyed     bool
	)

	for _, p := range order {
		if slices.Contains(set.Off, p) || (provider != "" && p != provider) {
			continue
		}

		model := cmp.Or(asked, set.Model(p, kind))

		for _, k := range s.leastRecentlyUsed(keys[p]) {
			keyed = true
			r := keyRoute(k)
			r.model = model

			if until, why, ok := s.restingUntil(r.id); ok {
				failures = append(failures, Failure{
					Provider: p, Model: model,
					Reason: "key " + k.Name + ": " + why + " until " + until.UTC().Format(time.RFC3339),
				})

				if firstFree.IsZero() || until.Before(firstFree) {
					firstFree = until
				}

				continue
			}

			tried = true

			s.use(r.id)

			err := ask(ctx, r)
			if err == nil {
				s.served(r.id)
				answered(p, model, failures)

				return nil
			}

			if ctx.Err() != nil {
				return ctx.Err()
			}

			// A request the named provider cannot take, such as a speed out of its range, is the caller's.
			if errors.Is(err, ErrInvalid) && provider != "" {
				return err
			}

			failures = append(failures, Failure{Provider: p, Model: model, Reason: "key " + k.Name + ": " + reasonOf(err)})

			s.cfg.Logger.WarnContext(ctx, "a speech provider failed",
				slog.String("event", "speech.provider_failed"), slog.String("provider", p),
				slog.String("kind", kind), slog.String("key", k.Name), slog.String("error", err.Error()))

			if !s.failed(r, err) {
				// Not the key's: another key of the provider would meet it too.
				break
			}
		}
	}

	switch {
	case !keyed:
		return fmt.Errorf("%w: no provider that is on has a key; add one on Settings → Gateway → Audio",
			ErrUnavailable)
	case !tried && !firstFree.IsZero():
		return &RestingError{Until: firstFree}
	}

	answered("", "", failures)

	return &FailedError{Failures: failures}
}
