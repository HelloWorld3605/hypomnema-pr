package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Soniox's realtime transcription (issue #820), as MemoryOS streams one track
// (memoryos-core/src/main/java/io/memoryos/voice/SonioxLiveTranscription.java):
//
//   - one WebSocket to wss://stt-rt.soniox.com/transcribe-websocket per stream, its key sent with the connection as a
//     bearer token (Soniox's websocket-api#authentication; the start request's api_key is deprecated), then the start
//     request: PCM16 24 kHz mono, endpoint detection, diarization when asked, the language hint and the Dictionary's
//     words as context.terms;
//   - the audio as binary frames, {"type":"keepalive"} to keep it open, and the end as an empty text frame (Soniox's
//     websocket-api#ending-the-stream; MemoryOS's empty binary frame is an empty chunk now);
//   - final tokens grouped into a segment that ends at a speaker change or an <end> endpoint; the non-final ones and
//     the segment being built are the preview; a final token that ends at or before the last segment given is a
//     replay's, and dropped.

// SonioxRealtimeModel is the realtime model the meetings stream to, the realtime sibling of SonioxSTTModel: Soniox's
// newest (docs.soniox.com /stt/models: stt-rt-v5 is removed on 2026-12-15; pipecat services/soniox/stt.py:122
// defaults to it; issue #1285, row 1).
const SonioxRealtimeModel = "stt-rt-v6"

// sonioxRealtime is Soniox's realtime protocol.
type sonioxRealtime struct{}

// sonioxDial opens one realtime stream with a key.
func (s *Service) sonioxDial(ctx context.Context, r route, req LiveRequest) (opened, error) {
	ctx, cancel := context.WithTimeout(ctx, liveConnectTimeout)
	defer cancel()

	//nolint:bodyclose // The library closes the handshake's body.
	conn, resp, err := websocket.Dial(ctx, s.cfg.SonioxRealtimeURL, &websocket.DialOptions{
		HTTPClient: s.client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + r.key.Value}, "User-Agent": {userAgent}},
	})
	if err != nil {
		if resp != nil && resp.StatusCode >= http.StatusBadRequest {
			return opened{}, refusal(resp, nil, s.now())
		}

		return opened{}, fmt.Errorf("no stream: %w", err)
	}

	conn.SetReadLimit(liveMaxMessage)

	start := map[string]any{
		"model": SonioxRealtimeModel, "audio_format": "pcm_s16le", "sample_rate": LiveSampleRate, "num_channels": 1,
		"enable_endpoint_detection": true, "enable_speaker_diarization": req.Speakers,
	}

	if req.Language != "" {
		start["language_hints"] = []string{req.Language}
		start["language_hints_strict"] = true
	}

	if len(req.Terms) > 0 {
		start["context"] = map[string]any{"terms": req.Terms}
	}

	body, err := json.Marshal(start)
	if err == nil {
		err = conn.Write(ctx, websocket.MessageText, body)
	}

	if err != nil {
		_ = conn.CloseNow()

		return opened{}, fmt.Errorf("starting the stream: %w", err)
	}

	return opened{conn: conn, proto: sonioxRealtime{}, route: r}, nil
}

func (sonioxRealtime) audio(pcm []byte) (websocket.MessageType, []byte) {
	return websocket.MessageBinary, pcm
}

func (sonioxRealtime) keepalive() []byte { return []byte(`{"type":"keepalive"}`) }

// end is an empty text frame (Soniox's websocket-api#ending-the-stream).
func (sonioxRealtime) end() (websocket.MessageType, []byte) { return websocket.MessageText, []byte{} }

type liveToken struct {
	Text    string `json:"text"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	IsFinal bool   `json:"is_final"`
	Speaker any    `json:"speaker"`
}

// message reads one message of Soniox; false when the stream is done with.
func (sonioxRealtime) message(ctx context.Context, l *Live, gen int, data []byte) bool {
	var m struct {
		Tokens    []liveToken `json:"tokens"`
		Finished  bool        `json:"finished"`
		ErrorCode any         `json:"error_code"`
		ErrorType string      `json:"error_type"`
	}

	if err := json.Unmarshal(data, &m); err != nil {
		l.failed(ctx, gen, "an unreadable message", nil)

		return false
	}

	if m.ErrorCode != nil {
		// The code and type say what to fix; the provider's own words may carry the account's details.
		l.failed(ctx, gen, fmt.Sprintf("the provider's error %v %s", m.ErrorCode, m.ErrorType), nil)

		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || gen != l.generation {
		return false
	}

	var (
		pending        strings.Builder
		pendingSpeaker string
	)

	for _, t := range m.Tokens {
		if t.Text == "<end>" {
			l.flush()

			continue
		}

		if t.Text == "" || t.Text == "<fin>" {
			continue
		}

		speaker := cmpOr(speakerOf(t.Speaker), "1")

		if !t.IsFinal {
			if pendingSpeaker == "" {
				pendingSpeaker = speaker
			}

			pending.WriteString(t.Text)

			continue
		}

		start := l.base + time.Duration(t.StartMs)*time.Millisecond
		end := l.base + time.Duration(t.EndMs)*time.Millisecond

		// A replay hears again the end of what was given: none of it is given twice.
		if l.replayed(start, end) {
			continue
		}

		if l.current != nil && l.current.speaker != speaker {
			l.flush()
		}

		if l.current == nil {
			l.current = &segmentBuilder{speaker: speaker, start: start, end: start}
		}

		l.current.text.WriteString(t.Text)
		l.current.end = max(l.current.end, end)
	}

	speaker := pendingSpeaker
	text := pending.String()

	if l.current != nil {
		speaker, text = l.current.speaker, l.current.text.String()+text
	}

	l.preview(speaker, text)

	if m.Finished {
		l.flush()
		l.closeFinished()

		return false
	}

	return true
}
