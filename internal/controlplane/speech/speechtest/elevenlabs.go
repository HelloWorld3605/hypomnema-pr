package speechtest

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// ElevenLabsStream is what one stream of the ElevenLabs fake was sent.
type ElevenLabsStream struct {
	// Key is the xi-api-key header; Query the session's settings.
	Key   string
	Query url.Values
	// Audio is every chunk's audio, decoded, in order; Keepalives the chunks without audio or commit; Commits the
	// chunks that commit.
	Audio      []byte
	Keepalives int
	Commits    int
	// Chunks are every message sent, as they came.
	Chunks []map[string]any
}

// ElevenLabsRealtime is a fake of ElevenLabs's realtime WebSocket (issue #1732). Refuse is asked before each
// connection, numbered from 0, for a status to refuse its handshake with (0 accepts it). Answer is asked after each
// chunk of audio, with the stream's number from 0, its query and the audio bytes it has had; it returns the messages
// to send and whether to drop the stream at once. End is asked on a commit, for the messages to send; nil sends an
// empty commit.
type ElevenLabsRealtime struct {
	Refuse func(connection int) int
	Answer func(stream int, query url.Values, received int) (messages []string, drop bool)
	End    func(stream int) []string

	mu          sync.Mutex
	streams     []*ElevenLabsStream
	connections int
}

// Streams returns a copy of what each stream was sent.
func (f *ElevenLabsRealtime) Streams() []ElevenLabsStream {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]ElevenLabsStream, 0, len(f.streams))
	for _, s := range f.streams {
		c := *s
		c.Audio = append([]byte(nil), s.Audio...)
		c.Chunks = append([]map[string]any(nil), s.Chunks...)
		out = append(out, c)
	}

	return out
}

// Connections is how many handshakes were asked, refused ones too.
func (f *ElevenLabsRealtime) Connections() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.connections
}

// Serve starts the fake and returns its WebSocket address.
func (f *ElevenLabsRealtime) Serve(t *testing.T) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)

	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/speech-to-text/realtime"
}

func (f *ElevenLabsRealtime) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	connection := f.connections
	f.connections++
	f.mu.Unlock()

	if f.Refuse != nil {
		if status := f.Refuse(connection); status != 0 {
			http.Error(w, "refused", status)

			return
		}
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}

	defer func() { _ = conn.CloseNow() }()

	conn.SetReadLimit(1 << 20)

	ctx := r.Context()
	stream := &ElevenLabsStream{Key: r.Header.Get("xi-api-key"), Query: r.URL.Query()}

	f.mu.Lock()
	n := len(f.streams)
	f.streams = append(f.streams, stream)
	f.mu.Unlock()

	send := func(messages []string) bool {
		for _, m := range messages {
			if conn.Write(ctx, websocket.MessageText, []byte(m)) != nil {
				return false
			}
		}

		return true
	}

	if !send([]string{`{"message_type":"session_started","session_id":"s"}`}) {
		return
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

		var chunk map[string]any
		_ = json.Unmarshal(data, &chunk)

		audio, _ := base64.StdEncoding.DecodeString(stringOf(chunk["audio_base_64"]))
		commit, _ := chunk["commit"].(bool)

		f.mu.Lock()
		stream.Chunks = append(stream.Chunks, chunk)
		stream.Audio = append(stream.Audio, audio...)
		received := len(stream.Audio)

		switch {
		case commit:
			stream.Commits++
		case len(audio) == 0:
			stream.Keepalives++
		}
		f.mu.Unlock()

		if commit {
			tail := Messages(Committed())
			if f.End != nil {
				tail = f.End(n)
			}

			if !send(tail) {
				return
			}

			continue
		}

		if len(audio) == 0 || f.Answer == nil {
			continue
		}

		messages, drop := f.Answer(n, stream.Query, received)
		if !send(messages) || drop {
			return
		}
	}
}

func stringOf(v any) string {
	s, _ := v.(string)

	return s
}

// Word is a word ElevenLabs heard, its times in the stream's seconds.
type Word struct {
	Text       string
	Start, End float64
}

// Partial is a partial_transcript.
func Partial(text string) string {
	return marshal(map[string]any{"message_type": "partial_transcript", "text": text})
}

// Committed is a commit as ElevenLabs sends it with timestamps asked: its committed_transcript, then its
// committed_transcript_with_timestamps with the words and the spacings between them, joined by a newline.
func Committed(words ...Word) string {
	var (
		texts []string
		out   []map[string]any
	)

	for i, w := range words {
		if i > 0 {
			out = append(out, map[string]any{"text": " ", "start": w.Start, "end": w.Start, "type": "spacing"})
		}

		out = append(out, map[string]any{"text": w.Text, "start": w.Start, "end": w.End, "type": "word"})
		texts = append(texts, w.Text)
	}

	text := strings.Join(texts, " ")

	return marshal(map[string]any{"message_type": "committed_transcript", "text": text}) + "\n" +
		marshal(map[string]any{"message_type": "committed_transcript_with_timestamps", "text": text, "words": out})
}

// Messages splits what Committed joins.
func Messages(joined ...string) []string {
	var out []string
	for _, j := range joined {
		out = append(out, strings.Split(j, "\n")...)
	}

	return out
}

func marshal(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return string(body)
}
