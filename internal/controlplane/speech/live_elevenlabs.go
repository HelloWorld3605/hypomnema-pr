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
	"time"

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
//   - once the end is sent, a commit of VAD may still come before the end's own, and each commit's timestamped copy
//     comes later than its plain one (LiveKit stt.py:622-633). So each plain commit waits for its timestamped copy,
//     as LiveKit pairs them (_turn_detection.py:173-190), and the stream is done once a commit came after the end,
//     none waits for its copy, and nothing more came for LiveKit's end-of-speech grace (_turn_detection.py:248-253:
//     the 1.5 s silence threshold plus 0.5 s); Live.Finish bounds the whole (the review of #1733, finding 1);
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

// ElevenLabsRealtimeModels are the models served over the realtime WebSocket (LiveKit's _REALTIME_MODELS, stt.py:96).
// ElevenLabs's GET /v1/models has no flag for transcription, so its entries with these ids are the live models
// offered; one it does not list is not (the review of #1733, finding 5).
func ElevenLabsRealtimeModels() []string { return []string{ElevenLabsRealtimeModel, "scribe_v3_live"} }

// elevenLabsEndQuiet is how long the stream waits, once the end is answered, for a commit still on its way: LiveKit's
// end-of-speech grace, the default 1.5 s silence threshold plus 0.5 s (_turn_detection.py:248-253).
const elevenLabsEndQuiet = 2 * time.Second

const (
	// elevenLabsMaxKeyterms and elevenLabsMaxKeyterm bound the realtime keyterms (elevenlabs-python realtime/scribe.py:
	// "maximum 50, each at most 20 characters").
	elevenLabsMaxKeyterms = 50
	elevenLabsMaxKeyterm  = 20
)

// elevenLabsRealtime is ElevenLabs's realtime protocol, with one stream's commits: those whose timestamped copy is
// still to come, those that came once the end was sent, and the wait for one more. Its fields are the track's l.mu's.
type elevenLabsRealtime struct {
	pending  int
	afterEnd int
	quiet    *time.Timer
}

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

	return opened{conn: conn, proto: &elevenLabsRealtime{}, route: r}, nil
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

func (*elevenLabsRealtime) audio(pcm []byte) (websocket.MessageType, []byte) {
	return websocket.MessageText, elevenLabsChunk(pcm, false)
}

func (*elevenLabsRealtime) keepalive() []byte { return elevenLabsChunk(nil, false) }

func (*elevenLabsRealtime) end() (websocket.MessageType, []byte) {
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
func (e *elevenLabsRealtime) message(ctx context.Context, l *Live, gen int, data []byte) bool {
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
	case "partial_transcript", "committed_transcript_with_timestamps", "committed_transcript":
	case "session_started":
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

	switch m.MessageType {
	case "partial_transcript":
		// A partial does not hold the stop: only a commit restarts the wait (the review of #1733, round 2).
		l.preview("", m.Text)

		return true
	}

	e.stopQuiet()

	switch m.MessageType {
	case "committed_transcript":
		// The commit's copy without timestamps: its words come with its timestamped copy.
		e.pending++
		if l.ended {
			e.afterEnd++
		}

		return true
	}

	e.pending = max(e.pending-1, 0)
	if l.ended {
		e.afterEnd++
	}

	l.commit(m.Text, m.Words)
	l.preview("", "")

	if l.ended && e.afterEnd > 0 && e.pending == 0 {
		// The end is answered: the stream is done unless another commit comes meanwhile.
		e.quiet = time.AfterFunc(elevenLabsEndQuiet, func() {
			l.mu.Lock()
			defer l.mu.Unlock()

			if !l.closed && gen == l.generation {
				l.flush()
				l.closeFinished()
			}
		})
	}

	return true
}

// stopQuiet stops the wait for one more commit. The caller holds l.mu.
func (e *elevenLabsRealtime) stopQuiet() {
	if e.quiet != nil {
		e.quiet.Stop()
		e.quiet = nil
	}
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
		if l.replayed(w.Text, start, end) {
			space = false

			continue
		}

		if l.current == nil {
			l.current = &segmentBuilder{start: start, end: start}
		} else if space {
			l.current.text.WriteString(" ")
		}

		space = false

		l.current.add(w.Text, start, end)
	}

	l.flush()
}
