package speech

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

// ElevenLabs's realtime transcription, Scribe realtime (issue #1732), as elevenlabs-python's ScribeRealtime
// (realtime/scribe.py, realtime/connection.py), pipecat's ElevenLabsRealtimeSTTService
// (services/elevenlabs/stt.py:482) and LiveKit's SpeechStream (livekit-plugins-elevenlabs .../stt.py) speak it:
//
//   - one WebSocket to wss://api.elevenlabs.io/v1/speech-to-text/realtime per stream, the key in xi-api-key, the
//     session's settings in the query: model_id, audio_format=pcm_24000 (the tracks' PCM16 24 kHz mono; pipecat
//     stt.py:465-479 names pcm_<rate>), commit_strategy=vad (the provider cuts a line where speech pauses),
//     include_timestamps=true, language_code when the meeting has a language, and the Dictionary's words as keyterms,
//     at most 50 of at most 20 characters (elevenlabs-python's keyterms; LiveKit stt.py:213-216);
//   - the audio as {"message_type":"input_audio_chunk","audio_base_64":…,"commit":false,"sample_rate":24000}, an
//     empty chunk to keep it open (LiveKit's keepalive_task), and the end as an empty chunk with commit true, which
//     makes the provider commit what it heard last (LiveKit's flush; elevenlabs-python's commit);
//   - a partial_transcript is the preview; each commit comes twice, and with timestamps asked only its
//     committed_transcript_with_timestamps is read (LiveKit's _final_message_type; pipecat's
//     _on_committed_transcript): its words become a line, at the meeting's time, those of a replay dropped;
//   - no speakers: scribe_v2_realtime tells none (pipecat's ElevenLabsRealtimeSTTSettings has no diarize), so a line
//     is the track's unnamed voice;
//   - an auth_error, quota_exceeded or rate_limited message is the key's refusal (LiveKit stt.py:994-1008 retries
//     none of the first two): the key rests as after a 401, a 402 or a 429, and the new stream asks the next key or
//     provider.

// ElevenLabsRealtimeModel is the realtime model a meeting streams to on ElevenLabs by default: pipecat's default
// (ElevenLabsRealtimeSTTService's settings) and LiveKit's realtime model (stt.py:96).
const ElevenLabsRealtimeModel = "scribe_v2_realtime"

// ElevenLabsRealtimeModels are the models served over the realtime WebSocket (LiveKit's _REALTIME_MODELS, stt.py:96):
// ElevenLabs's GET /v1/models lists the text-to-speech models, with no flag for transcription.
func ElevenLabsRealtimeModels() []string { return []string{ElevenLabsRealtimeModel, "scribe_v3_live"} }

// elevenLabsRealtimeInfo are the realtime models, for the owner's choice of the live kind.
func elevenLabsRealtimeInfo() []ModelInfo {
	out := make([]ModelInfo, 0, len(ElevenLabsRealtimeModels()))
	for _, m := range ElevenLabsRealtimeModels() {
		out = append(out, ModelInfo{ID: m, Name: m, Provider: ProviderElevenLabs, Kind: KindLive, Languages: []string{}})
	}

	return out
}

const (
	// elevenLabsMaxKeyterms and elevenLabsMaxKeyterm bound the realtime keyterms (elevenlabs-python realtime/scribe.py:
	// "maximum 50, each at most 20 characters").
	elevenLabsMaxKeyterms = 50
	elevenLabsMaxKeyterm  = 20
)

// elevenLabsRealtime is ElevenLabs's realtime protocol.
type elevenLabsRealtime struct{}

// elevenLabsDial opens one realtime stream with a key.
func (s *Service) elevenLabsDial(ctx context.Context, r route, req LiveRequest) (opened, error) {
	ctx, cancel := context.WithTimeout(ctx, liveConnectTimeout)
	defer cancel()

	endpoint := s.cfg.ElevenLabsRealtimeURL + "?" + elevenLabsRealtimeQuery(r.model, req)

	//nolint:bodyclose // The library closes the handshake's body.
	conn, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: s.client,
		HTTPHeader: http.Header{"xi-api-key": {r.key.Value}, "User-Agent": {userAgent}},
	})
	if err != nil {
		if resp != nil && resp.StatusCode >= http.StatusBadRequest {
			return opened{}, refusal(resp, nil, s.now())
		}

		return opened{}, fmt.Errorf("no stream: %w", err)
	}

	conn.SetReadLimit(liveMaxMessage)

	return opened{conn: conn, proto: elevenLabsRealtime{}, route: r}, nil
}

// elevenLabsRealtimeQuery is a session's settings, in elevenlabs-python's order (_build_websocket_url).
func elevenLabsRealtimeQuery(model string, req LiveRequest) string {
	q := []string{
		"model_id=" + url.QueryEscape(model), "audio_format=pcm_" + strconv.Itoa(LiveSampleRate),
		"commit_strategy=vad",
	}

	if req.Language != "" {
		q = append(q, "language_code="+url.QueryEscape(req.Language))
	}

	q = append(q, "include_timestamps=true")

	for _, term := range keyterms(req.Terms) {
		q = append(q, "keyterms="+url.QueryEscape(term))
	}

	return strings.Join(q, "&")
}

// keyterms are the words to hear right that the realtime API takes: the first 50 of at most 20 characters.
func keyterms(terms []string) []string {
	var out []string

	for _, t := range terms {
		t = strings.TrimSpace(t)
		if t == "" || len([]rune(t)) > elevenLabsMaxKeyterm {
			continue
		}

		out = append(out, t)
		if len(out) == elevenLabsMaxKeyterms {
			break
		}
	}

	return out
}

func elevenLabsChunk(pcm []byte, commit bool) []byte {
	body, err := json.Marshal(map[string]any{
		"message_type": "input_audio_chunk", "audio_base_64": base64.StdEncoding.EncodeToString(pcm),
		"commit": commit, "sample_rate": LiveSampleRate,
	})
	if err != nil {
		panic(err) // a map of strings, a bool and an int always marshals
	}

	return body
}

func (elevenLabsRealtime) audio(pcm []byte) (websocket.MessageType, []byte) {
	return websocket.MessageText, elevenLabsChunk(pcm, false)
}

func (elevenLabsRealtime) keepalive() []byte { return elevenLabsChunk(nil, false) }

func (elevenLabsRealtime) end() (websocket.MessageType, []byte) {
	return websocket.MessageText, elevenLabsChunk(nil, true)
}

type elevenLabsLiveWord struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Type  string  `json:"type"`
}

// elevenLabsRefusal is a message that refuses the stream's key, as the refusal it stands for; nil for any other.
func elevenLabsRefusal(messageType string) error {
	switch messageType {
	case "auth_error":
		return &providerError{status: http.StatusUnauthorized}
	case "quota_exceeded":
		return &providerError{status: http.StatusPaymentRequired, noCredits: true}
	case "rate_limited":
		return &providerError{status: http.StatusTooManyRequests}
	}

	return nil
}

// message reads one message of ElevenLabs; false when the stream is done with.
func (elevenLabsRealtime) message(ctx context.Context, l *Live, gen int, data []byte) bool {
	var m struct {
		MessageType string               `json:"message_type"`
		Text        string               `json:"text"`
		Words       []elevenLabsLiveWord `json:"words"`
	}

	if err := json.Unmarshal(data, &m); err != nil {
		l.failed(ctx, gen, "an unreadable message", nil)

		return false
	}

	switch m.MessageType {
	case "partial_transcript", "committed_transcript_with_timestamps":
	case "session_started", "committed_transcript":
		// The session's id, and the commit's copy without timestamps, which the next message repeats.
		return true
	default:
		// Any other message is an error (elevenlabs-python's RealtimeEvents); its type says what to fix, its words
		// may carry the account's details.
		l.failed(ctx, gen, "the provider's error "+m.MessageType, elevenLabsRefusal(m.MessageType))

		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || gen != l.generation {
		return false
	}

	if m.MessageType == "partial_transcript" {
		l.preview("", m.Text)

		return true
	}

	l.commit(m.Text, m.Words)
	l.preview("", "")

	if l.ended {
		// The end's commit: the last words are given.
		l.closeFinished()

		return false
	}

	return true
}

// commit gives a committed transcript as a line: its words at the meeting's time, a replay's dropped. The caller
// holds l.mu.
func (l *Live) commit(text string, words []elevenLabsLiveWord) {
	if len(words) == 0 {
		// No times: the line is at the stream's start, as LiveKit reads one (_process_stream_event).
		l.current = &segmentBuilder{start: l.base, end: l.base}
		l.current.text.WriteString(text)
		l.flush()

		return
	}

	space := false

	for _, w := range words {
		if w.Type == "spacing" {
			space = true

			continue
		}

		start := l.base + seconds(w.Start)
		end := l.base + seconds(w.End)

		// A replay hears again the end of what was given: none of it is given twice.
		if end <= l.lastEnd {
			space = false

			continue
		}

		if l.current == nil {
			l.current = &segmentBuilder{start: start, end: start}
		} else if space {
			l.current.text.WriteString(" ")
		}

		space = false

		l.current.text.WriteString(w.Text)
		l.current.end = max(l.current.end, end)
	}

	l.flush()
}
