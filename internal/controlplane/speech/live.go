package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"
)

// A meeting recorded live streams each track to a provider's realtime transcription (issue #820), as MemoryOS
// streams one track (memoryos-core/src/main/java/io/memoryos/voice/SonioxLiveTranscription.java, after anarlog's
// listener). The track and its new streams are kept here, the same for every provider; each provider's stream is a
// realtime protocol behind one interface (issue #1732), as pipecat's Soniox and ElevenLabs services are both a
// WebsocketSTTService (services/soniox/stt.py, services/elevenlabs/stt.py:482) and LiveKit's are its stt.STT
// streams (livekit-plugins-soniox, livekit-plugins-elevenlabs .../stt.py):
//
//   - the stream is asked of the speech-to-text providers that are on and have a key, in the owner's order for
//     speech-to-text, each provider's keys as every speech call asks them (Service.each): a key's refusal rests it
//     and the next key is asked, any other failure the next provider (issue #1732);
//   - Soniox's stream is live_soniox.go, ElevenLabs's live_elevenlabs.go;
//   - the audio as the provider takes it, a keepalive after five seconds without audio, and the end, after which
//     the provider gives the last words;
//   - when the provider's stream fails, a new one after 2/5/10/20/30 seconds, the provider it was using asked first
//     and then the next one (issue #1732), the last five seconds of audio sent replayed, then the audio not yet sent
//     (kept meanwhile up to LiveMaxBehind), and the new stream's times shifted by the audio before them, so the
//     meeting's clock goes on;
//   - no line twice: a final word of a replay that ends at or before the end of the last segment given is dropped
//     (the review of issue #820, finding 7, which MemoryOS lacks); after a failover the new provider times the same
//     words a little apart from the old one, so a word that starts before that end is dropped too (the review of
//     #1733, finding 3);
//   - each provider counts the audio it was sent, the replay included: a replayed second is counted on the provider
//     that heard it again, not on the one that failed (the review of #1733, finding 4).
//
// Audio and text are never logged.

// The realtime stream's format and timings (SonioxLiveTranscription's).
const (
	// LiveSampleRate is the PCM16 mono sample rate the stream takes; LiveBytesPerSecond its bytes a second.
	LiveSampleRate     = 24_000
	LiveBytesPerSecond = LiveSampleRate * 2

	liveReplay         = 5 * time.Second
	liveConnectTimeout = 15 * time.Second
	liveKeepaliveAfter = 5 * time.Second
	liveFinishTimeout  = 15 * time.Second
	liveWriteTimeout   = 10 * time.Second
	// LiveMaxBehind bounds the audio waiting to be sent to the provider: a stream that falls further behind ends
	// (issue #820, review finding 9).
	LiveMaxBehind = 30 * time.Second
	// liveMaxMessage bounds one message of the provider.
	liveMaxMessage = 4 << 20
)

// liveBackoff is the wait before each new stream after a failure (MemoryOS's BACKOFF).
var liveBackoff = []time.Duration{
	2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second,
}

// ErrBehind says the provider took the audio slower than it came, past LiveMaxBehind.
var ErrBehind = errors.New("the speech provider fell behind the audio")

// LiveRequest is how a track is to be heard.
type LiveRequest struct {
	// Language is an ISO-639-1 hint; empty: the provider finds it.
	Language string
	// Speakers asks who spoke when, of a provider that tells it.
	Speakers bool
	Terms    []string
	// Offset is the meeting's time of the first sample sent.
	Offset time.Duration
	// After is where the last line kept of this track ends, or negative for none: a final word that ends at or
	// before it is not given again.
	After time.Duration
}

// LiveListener is told what the stream hears. Its calls come one at a time, in order.
type LiveListener struct {
	// Opened is told who hears the track each time a stream opens: the first, and each new one after a failure.
	Opened func(provider, model string)
	// Preview is the speech not yet final, which replaces the one before; empty when there is none.
	Preview func(speaker, text string)
	// Segment is a stretch one voice said, final.
	Segment func(Segment)
	// Failed: the provider failed after every new stream was tried, or fell behind.
	Failed func(err error)
}

// LiveUsage is how much of a track's audio a provider's model heard.
type LiveUsage struct {
	Provider, Model string
	Audio           time.Duration
}

// realtime is one provider's realtime protocol, for one stream: the frames sent and the messages read. Its calls are
// made by the stream's one writer and one reader.
type realtime interface {
	// audio is a frame of PCM16 as the provider takes it.
	audio(pcm []byte) (websocket.MessageType, []byte)
	// keepalive is what keeps a stream without audio open.
	keepalive() []byte
	// end ends the stream: the provider gives the last words, then is done.
	end() (websocket.MessageType, []byte)
	// message reads one of the provider's messages into the track; false when the stream is done with.
	message(ctx context.Context, l *Live, gen int, data []byte) bool
}

// Live is one track's realtime stream.
type Live struct {
	svc      *Service
	req      LiveRequest
	listener LiveListener
	backoff  []time.Duration

	mu sync.Mutex
	// provider and model hear the stream now; route is the key it was opened with, proto its protocol.
	provider, model string
	route           route
	proto           realtime
	conn            *websocket.Conn
	generation      int
	attempt         int
	// queue is the audio given and not yet sent to any stream, kept across a new stream up to LiveMaxBehind;
	// queued its bytes.
	queue  [][]byte
	queued int
	// replay is the retained audio a new stream is sent again before the queue; replayBytes its bytes.
	replay      []liveFrame
	replayBytes int
	// retained is the last liveReplay of audio sent, replayed into a new stream.
	retained      []liveFrame
	retainedBytes int
	sent          int64
	// usage is the audio each provider's model was sent, in the order they heard it; heardBy is the stream's own.
	usage    []liveHeard
	heardBy  int
	base     time.Duration
	lastSend time.Time
	current  *segmentBuilder
	lastEnd  time.Duration
	// lastBy is the provider that heard the last segment given, lastWords its words; empty for none, or one kept
	// before the stream.
	lastBy       string
	lastWords    []heardWord
	finishing    bool
	ended        bool
	reconnecting bool
	// retry is the wait before a new stream is asked for, if any.
	retry        *time.Timer
	closed       bool
	finished     chan struct{}
	finishedOnce sync.Once
	wake         chan struct{}
	stop         chan struct{}
	stopOnce     sync.Once

	events      []func()
	eventWake   chan struct{}
	eventsDone  chan struct{}
	eventsEnded bool
}

type liveHeard struct {
	provider, model string
	bytes           int64
}

// liveFrame is audio sent, and the usage it is counted on.
type liveFrame struct {
	pcm []byte
	by  int
}

type segmentBuilder struct {
	speaker    string
	start, end time.Duration
	text       strings.Builder
	// words are its words with their times, to tell another provider's replay of them.
	words []heardWord
}

// heardWord is a word of a segment, as the provider gave it.
type heardWord struct {
	text       string
	start, end time.Duration
}

// add puts a word at the end of the segment.
func (b *segmentBuilder) add(text string, start, end time.Duration) {
	b.text.WriteString(text)
	b.end = max(b.end, end)
	b.words = append(b.words, heardWord{text: text, start: start, end: end})
}

// opened is a stream a provider's key gave.
type opened struct {
	conn  *websocket.Conn
	proto realtime
	route route
	// provider and model hear it.
	provider, model string
}

// Live opens a realtime stream for one track with the first provider that answers, in the speech-to-text order.
func (s *Service) Live(ctx context.Context, req LiveRequest, listener LiveListener) (*Live, error) {
	l := &Live{
		svc: s, req: req, listener: listener, backoff: s.liveBackoff(), base: req.Offset, lastEnd: req.After,
		finished: make(chan struct{}), wake: make(chan struct{}, 1), stop: make(chan struct{}),
		eventWake: make(chan struct{}, 1), eventsDone: make(chan struct{}), lastSend: s.now(),
	}

	stream, err := l.dial(ctx, "")
	if err != nil {
		return nil, err
	}

	l.mu.Lock()
	l.use(stream)
	l.mu.Unlock()

	// The stream lives until it is finished or closed, past the request that opened it.
	streaming := context.WithoutCancel(ctx)

	go l.dispatch()
	go l.write(streaming)
	go l.read(streaming, stream.conn, stream.proto, 0)

	return l, nil
}

func (s *Service) liveBackoff() []time.Duration {
	if s.cfg.LiveBackoff != nil {
		return s.cfg.LiveBackoff
	}

	return liveBackoff
}

// Provider and Model say who hears the stream now, or heard it last.
func (l *Live) Provider() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.provider
}

func (l *Live) Model() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.model
}

// Sent is how much audio the stream was given.
func (l *Live) Sent() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	return bytesToDuration(l.sent)
}

// Usage is the audio given, by the provider and model that heard it, in the order they did; the audio given and not
// sent to any is the last one's. Its sum is Sent.
func (l *Live) Usage() []LiveUsage {
	l.mu.Lock()
	defer l.mu.Unlock()

	left, now := l.sent, lastOf(l.usage, l.provider, l.model)
	for _, u := range l.usage {
		left -= u.bytes
	}

	out := make([]LiveUsage, 0, len(l.usage))

	for i, u := range l.usage {
		bytes := u.bytes
		if i == now {
			bytes += left
		}

		out = append(out, LiveUsage{Provider: u.provider, Model: u.model, Audio: bytesToDuration(bytes)})
	}

	return out
}

// lastOf is the index of a provider's model among the heard.
func lastOf(heard []liveHeard, provider, model string) int {
	for i := len(heard) - 1; i >= 0; i-- {
		if heard[i].provider == provider && heard[i].model == model {
			return i
		}
	}

	return -1
}

// dial asks the providers that are on in turn for a stream, first the one named, if any.
func (l *Live) dial(ctx context.Context, first string) (opened, error) {
	var out opened

	err := l.svc.eachFrom(ctx, KindLive, "", "", false, first, func(ctx context.Context, r route) error {
		var (
			stream opened
			err    error
		)

		if r.key.Provider == ProviderSoniox {
			stream, err = l.svc.sonioxDial(ctx, r, l.req)
		} else {
			stream, err = l.svc.elevenLabsDial(ctx, r, l.req)
		}

		out = stream

		return err
	}, func(provider, model string, _ []Failure) {
		out.provider, out.model = provider, model
	})
	if err != nil {
		return opened{}, err
	}

	return out, nil
}

// use makes a stream the one heard, and tells who hears it. The caller holds l.mu.
func (l *Live) use(s opened) {
	l.conn, l.proto, l.route = s.conn, s.proto, s.route
	l.provider, l.model = s.provider, s.model

	if lastOf(l.usage, s.provider, s.model) < 0 {
		l.usage = append(l.usage, liveHeard{provider: s.provider, model: s.model})
	}

	l.heardBy = lastOf(l.usage, s.provider, s.model)

	l.emit(func() {
		if l.listener.Opened != nil {
			l.listener.Opened(s.provider, s.model)
		}
	})
}

// Append gives the stream audio, PCM16 24 kHz mono. It is refused once the stream ends, and with ErrBehind when the
// provider has not taken the last LiveMaxBehind of audio.
func (l *Live) Append(pcm []byte) error {
	if len(pcm)%2 != 0 {
		return fmt.Errorf("%w: PCM16 audio is whole samples", ErrInvalid)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || l.finishing {
		return errors.New("the stream takes no more audio")
	}

	if len(pcm) == 0 {
		// Nothing to send; an empty frame would be taken for the end.
		return nil
	}

	// The audio not yet sent waits, while a new stream is awaited too, up to the bound (the issue's row #11).
	if int64(l.queued+len(pcm)) > durationToBytes(LiveMaxBehind) {
		return ErrBehind
	}

	frame := append([]byte(nil), pcm...)
	l.sent += int64(len(frame))
	l.queue = append(l.queue, frame)
	l.queued += len(frame)
	l.signal(l.wake)

	return nil
}

// Finish ends the stream: the audio given is sent, then the end, and the last segments are given before it returns,
// or after liveFinishTimeout, or when ctx ends. While a new stream is awaited after a failure, it waits for it and
// sends it the audio not yet sent (the review of #827, finding 1); a wait before asking for it is cut short.
func (l *Live) Finish(ctx context.Context) {
	l.mu.Lock()

	if l.closed || l.finishing {
		l.mu.Unlock()
		l.waitEvents(ctx)

		return
	}

	l.finishing = true

	switch {
	case l.conn != nil:
	case l.reconnecting:
		if l.retry != nil && l.retry.Stop() {
			l.retry = nil
			gen := l.generation

			// The new stream lives past this call, as the first did (Live).
			go l.reconnect(context.WithoutCancel(ctx), gen)
		}
	default:
		// The provider gave up: nothing can hear the audio left.
		l.flush()
		l.closeFinished()
	}

	l.signal(l.wake)
	l.mu.Unlock()

	timer := time.NewTimer(liveFinishTimeout)
	defer timer.Stop()

	select {
	case <-l.finished:
	case <-timer.C:
	case <-ctx.Done():
	}

	l.mu.Lock()
	l.flush()
	l.mu.Unlock()

	l.Close()
	l.waitEvents(ctx)
}

// Close ends the stream at once: the words already final are given, as MemoryOS's close flushes
// (SonioxLiveTranscription.close); what was not final is not.
func (l *Live) Close() {
	l.mu.Lock()

	if l.closed {
		l.mu.Unlock()

		return
	}

	l.closed = true
	conn := l.conn
	l.conn = nil
	l.reconnecting = false

	if l.retry != nil {
		l.retry.Stop()
		l.retry = nil
	}

	l.queue, l.queued = nil, 0
	l.replay, l.replayBytes = nil, 0
	l.retained, l.retainedBytes = nil, 0
	l.generation++
	l.flush()
	l.endEvents()
	l.mu.Unlock()

	l.stopOnce.Do(func() { close(l.stop) })
	l.closeFinished()

	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}
}

// Done is closed once the stream has ended and every call to its listener was made: the last segments are kept.
func (l *Live) Done() <-chan struct{} { return l.eventsDone }

func (l *Live) waitEvents(ctx context.Context) {
	select {
	case <-l.eventsDone:
	case <-ctx.Done():
	}
}

func (l *Live) closeFinished() { l.finishedOnce.Do(func() { close(l.finished) }) }

func (l *Live) signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// write sends the queued audio, a keepalive while none flows, and the end once finishing; it is the one writer of
// every stream, so frames keep their order.
func (l *Live) write(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		select {
		case <-l.stop:
			return
		case <-l.wake:
		case <-tick.C:
		}

		for {
			l.mu.Lock()

			conn, proto, gen := l.conn, l.proto, l.generation
			if conn == nil {
				l.mu.Unlock()

				break
			}

			var (
				frame   []byte
				typ     = websocket.MessageBinary
				message = ""
			)

			switch {
			case len(l.replay) > 0:
				f := l.replay[0]
				l.replay = l.replay[1:]
				l.replayBytes -= len(f.pcm)
				l.heard(f)
				l.lastSend = l.svc.now()
				typ, frame = proto.audio(f.pcm)
			case len(l.queue) > 0:
				pcm := l.queue[0]
				l.queue = l.queue[1:]
				l.queued -= len(pcm)
				l.heard(liveFrame{pcm: pcm, by: -1})
				l.lastSend = l.svc.now()
				typ, frame = proto.audio(pcm)
			case l.finishing && !l.ended:
				l.ended = true
				typ, frame = proto.end()
				message = "end"
			case !l.finishing && l.svc.now().Sub(l.lastSend) >= liveKeepaliveAfter:
				l.lastSend = l.svc.now()
				typ, frame, message = websocket.MessageText, proto.keepalive(), "keepalive"
			default:
				l.mu.Unlock()
			}

			if frame == nil {
				break
			}

			l.mu.Unlock()

			wctx, cancel := context.WithTimeout(ctx, liveWriteTimeout)
			err := conn.Write(wctx, typ, frame)

			cancel()

			if err != nil {
				l.failed(ctx, gen, cmpOr(message, "sending audio")+" failed", nil)
			}
		}
	}
}

// heard counts audio sent on the provider that hears the stream now and retains it: a replayed frame moves from the
// provider it was counted on, so the sum stays the audio given. The caller holds l.mu.
func (l *Live) heard(f liveFrame) {
	n := int64(len(f.pcm))
	if f.by >= 0 {
		l.usage[f.by].bytes -= n
	}

	l.usage[l.heardBy].bytes += n
	l.retain(liveFrame{pcm: f.pcm, by: l.heardBy})
}

// read reads one stream's messages until it closes.
func (l *Live) read(ctx context.Context, conn *websocket.Conn, proto realtime, gen int) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			l.mu.Lock()
			finishing := l.finishing && gen == l.generation
			l.mu.Unlock()

			if finishing {
				l.mu.Lock()
				l.flush()
				l.mu.Unlock()
				l.closeFinished()

				return
			}

			l.failed(ctx, gen, "the stream closed", nil)

			return
		}

		if !proto.message(ctx, l, gen, data) {
			return
		}
	}
}

// failed ends a broken stream and opens a new one after a wait, unless the stream was finishing or every wait was
// spent. A refusal of the stream's key (cause) rests the key, as a refusal of any speech call does, so the new
// stream asks the next key or provider (issue #1732).
func (l *Live) failed(ctx context.Context, gen int, reason string, cause error) {
	l.mu.Lock()

	if l.closed || gen != l.generation || l.conn == nil {
		l.mu.Unlock()

		return
	}

	if cause != nil {
		l.svc.failed(l.route, cause)
	}

	broken := l.conn
	l.conn = nil
	l.generation++
	// What the new stream did not get to send again stays to be replayed; the queue waits for the next stream.
	for _, f := range l.replay {
		l.retain(f)
	}

	l.replay, l.replayBytes = nil, 0
	l.flush()
	l.emit(func() {
		if l.listener.Preview != nil {
			l.listener.Preview("", "")
		}
	})

	switch {
	case l.finishing:
		l.closeFinished()
	case l.attempt >= len(l.backoff):
		l.reconnecting = false
		l.svc.cfg.Logger.WarnContext(ctx, "a live transcription gave up", slog.String("event", "speech.live_abandoned"),
			slog.Int("attempts", l.attempt), slog.String("provider", l.provider), slog.String("reason", reason))
		l.emit(func() {
			if l.listener.Failed != nil {
				l.listener.Failed(fmt.Errorf("%w: %s", ErrFailed, reason))
			}
		})
	default:
		wait := l.backoff[l.attempt]
		l.attempt++
		next := l.generation

		l.svc.cfg.Logger.WarnContext(ctx, "a live transcription failed; opening a new one",
			slog.String("event", "speech.live_reconnecting"), slog.Int("attempt", l.attempt),
			slog.String("provider", l.provider), slog.String("reason", reason))
		l.reconnecting = true
		l.retry = time.AfterFunc(wait, func() { l.reconnect(ctx, next) })
	}

	l.mu.Unlock()

	_ = broken.Close(websocket.StatusNormalClosure, "reconnect")
}

// reconnect opens a new stream, the provider it was using asked first, replays the retained audio into it and
// shifts its times to the meeting's clock. A stream finishing meanwhile still gets it: the audio waiting is sent to
// it before the end.
func (l *Live) reconnect(base context.Context, gen int) {
	l.mu.Lock()
	stale := l.closed || gen != l.generation
	l.retry = nil
	first := l.provider
	l.mu.Unlock()

	if stale {
		return
	}

	// Each provider's open has its own liveConnectTimeout (sonioxDial, elevenLabsDial), so one that hangs its
	// handshake falls through to the next within this new stream (the review of #1733, finding 2).
	stream, err := l.dial(base, first)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || gen != l.generation {
		if stream.conn != nil {
			_ = stream.conn.CloseNow()
		}

		return
	}

	if err != nil {
		if l.finishing {
			// Finishing waits for no further try.
			l.reconnecting = false
			l.flush()
			l.closeFinished()

			return
		}

		if l.attempt >= len(l.backoff) {
			l.reconnecting = false

			l.emit(func() {
				if l.listener.Failed != nil {
					l.listener.Failed(err)
				}
			})

			return
		}

		wait := l.backoff[l.attempt]
		l.attempt++
		l.retry = time.AfterFunc(wait, func() { l.reconnect(base, gen) })

		return
	}

	// Anarlog's replay offset: the new stream starts at the replayed tail, which the audio not yet sent follows, not
	// at the recording's start.
	l.use(stream)
	l.reconnecting = false
	l.replay, l.replayBytes = l.retained, l.retainedBytes
	l.retained, l.retainedBytes = nil, 0
	l.base = l.req.Offset + bytesToDuration(l.sent-int64(l.queued+l.replayBytes))
	l.signal(l.wake)

	go l.read(base, stream.conn, stream.proto, gen)
}

// retain keeps a frame sent among the last liveReplay of audio. The caller holds l.mu.
func (l *Live) retain(f liveFrame) {
	l.retained = append(l.retained, f)
	l.retainedBytes += len(f.pcm)

	for len(l.retained) > 1 && l.retainedBytes-len(l.retained[0].pcm) >= int(durationToBytes(liveReplay)) {
		l.retainedBytes -= len(l.retained[0].pcm)
		l.retained = l.retained[1:]
	}
}

// replayed says whether a final word was given already: it ends at or before the last segment given; or, heard by
// another provider than that segment's, which times the same words a little apart, it reaches back into that
// segment's end (starts at or before it) and is one of its words there, by its letters and digits (case and
// punctuation aside). A new word timed into the old end is kept (the review of #1733, rounds 1 and 2; no reference
// replays audio into another provider, so the rule is this one). The caller holds l.mu.
func (l *Live) replayed(text string, start, end time.Duration) bool {
	if end <= l.lastEnd {
		return true
	}

	if l.lastBy == "" || l.lastBy == l.provider || start > l.lastEnd {
		return false
	}

	said := wordKey(text)

	for _, w := range l.lastWords {
		if w.end >= start && (said == "" || wordKey(w.text) == said) {
			return true
		}
	}

	return false
}

// wordKey is a word's letters and digits, in lower case.
func wordKey(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}

		return -1
	}, text)
}

// flush gives the segment being built, if any. The caller holds l.mu.
func (l *Live) flush() {
	seg := l.current
	l.current = nil

	if seg == nil {
		return
	}

	text := strings.TrimSpace(seg.text.String())
	if text == "" {
		return
	}

	l.lastEnd = max(l.lastEnd, seg.end)
	l.lastBy, l.lastWords = l.provider, seg.words
	out := Segment{Start: seg.start, End: seg.end, Text: text, Speaker: seg.speaker}

	l.emit(func() {
		if l.listener.Segment != nil {
			l.listener.Segment(out)
		}
	})
}

// preview gives the speech not yet final. The caller holds l.mu.
func (l *Live) preview(speaker, text string) {
	text = strings.TrimSpace(text)
	l.emit(func() {
		if l.listener.Preview != nil {
			l.listener.Preview(speaker, text)
		}
	})
}

// emit queues a call to the listener; the caller holds l.mu. The calls are made one at a time, in order, outside
// the lock, so a listener that stores a line or writes to a socket never holds the audio back.
func (l *Live) emit(call func()) {
	if l.eventsEnded {
		return
	}

	l.events = append(l.events, call)
	l.signal(l.eventWake)
}

// endEvents lets the dispatcher end once the calls queued are made. The caller holds l.mu.
func (l *Live) endEvents() {
	l.eventsEnded = true
	l.signal(l.eventWake)
}

func (l *Live) dispatch() {
	defer close(l.eventsDone)

	for range l.eventWake {
		for {
			l.mu.Lock()

			if len(l.events) == 0 {
				done := l.eventsEnded
				l.mu.Unlock()

				if done {
					return
				}

				break
			}

			call := l.events[0]
			l.events = l.events[1:]
			l.mu.Unlock()

			call()
		}
	}
}

func bytesToDuration(n int64) time.Duration {
	return time.Duration(n) * time.Second / LiveBytesPerSecond
}

func durationToBytes(d time.Duration) int64 {
	return int64(d / time.Millisecond * LiveBytesPerSecond / 1000)
}
