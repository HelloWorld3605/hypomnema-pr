package meetings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
)

// A meeting recorded live from the browser (issue #820), as MemoryOS records one
// (memoryos-core/.../meeting/MeetingService.java openTrack and end; docs/specs/meeting.md "Recording a track"): the
// owner's microphone, and online a shared tab, each a track streamed to the realtime transcription of the first
// speech-to-text provider that answers, in the owner's order (speech.Live; issue #1732), its lines kept as they are
// final, and who heard it kept on the meeting. Unlike MemoryOS the audio is kept (owner, 2026-11-18): each
// track's PCM is written at its place on the meeting's clock, so a gap stays silent and audio sent again is written
// over itself, and the tracks are mixed into one WAV when the meeting ends (wav.go).

const (
	// MaxTrack bounds what one track records (MemoryOS MAX_TRACK, Soniox's 300 minutes a stream).
	MaxTrack = 5 * time.Hour
	// endWait bounds how long ending waits for a track's last words (MemoryOS's FINISH_TIMEOUT_MS in the browser).
	endWait = 20 * time.Second
)

// Errors a track is refused or ended with; the socket names them to the browser.
var (
	// ErrBusy: the track is already being recorded by another socket.
	ErrBusy = errors.New("the track is already being recorded")
	// ErrTooLong: the track recorded MaxTrack.
	ErrTooLong = errors.New("a track records at most five hours")
	// ErrNotRecording: the meeting is not being recorded.
	ErrNotRecording = fmt.Errorf("%w: the meeting is not being recorded", storeerr.ErrConflict)
)

// LiveStart is a meeting the owner starts recording.
type LiveStart struct {
	Kind     string
	Title    string
	Language string
	People   []string
}

// StartLive records a meeting that starts recording now; refused while another is recording.
func (s *Service) StartLive(ctx context.Context, ls LiveStart) (meetingstore.Meeting, error) {
	ls.Language = strings.ToLower(strings.TrimSpace(ls.Language))
	if ls.Language != "" && !languagePattern.MatchString(ls.Language) {
		return meetingstore.Meeting{}, fmt.Errorf("%w: the language is a two-letter ISO 639-1 code, such as vi",
			ErrInvalid)
	}

	return s.cfg.Store.CreateLive(ctx, meetingstore.NewLive{
		Kind: ls.Kind, Title: ls.Title, Language: ls.Language, People: ls.People,
	})
}

// Recordable says whether a track of a meeting may be recorded now: the meeting is live and recording, and an in
// person meeting records the microphone only.
func (s *Service) Recordable(ctx context.Context, id, track string) (meetingstore.Meeting, error) {
	m, err := s.cfg.Store.Get(ctx, id)
	if err != nil {
		return meetingstore.Meeting{}, err
	}

	switch {
	case m.Source != meetingstore.SourceLive || m.State != meetingstore.Recording:
		return meetingstore.Meeting{}, ErrNotRecording
	case track != meetingstore.TrackMic && track != meetingstore.TrackTab:
		return meetingstore.Meeting{}, fmt.Errorf("%w: a track is mic or tab", ErrInvalid)
	case track == meetingstore.TrackTab && m.Kind != meetingstore.Online:
		return meetingstore.Meeting{}, fmt.Errorf("%w: an in-person meeting records the microphone only", ErrInvalid)
	}

	return m, nil
}

// TrackListener is told what a track hears, one call at a time.
type TrackListener struct {
	// Preview is what is being said and is not final yet; empty when nothing is.
	Preview func(speaker, text string)
	// Line is a line kept.
	Line func(meetingstore.Line)
	// Failed: the track ended on its own; err says why (speech.ErrFailed, speech.ErrBehind, ErrNotRecording…).
	Failed func(err error)
}

// Track is one track being recorded. It is kept among the meeting's tracks from the moment it starts opening until
// its last words are kept, so a second socket is refused busy and the meeting's end or deletion finds it while it
// opens, once it has opened, after it failed to and while its last words are on their way.
type Track struct {
	svc     *Service
	id      string
	track   string
	opened  time.Time
	failure func(error)

	mu   sync.Mutex
	live *speech.Live
	file *os.File
	pos  int64
	// ending: the track is being ended, and takes no more audio; its opening, which takes its stream under the same
	// lock, closes the stream if ending came first (the review of #827, finding 3).
	ending bool
	closed bool
	done   chan struct{}
}

func trackKey(id, track string) string { return id + "/" + track }

// OpenTrack starts recording a track at offset on the meeting's clock: the time of its first sample, so a socket that
// reconnects, or a meeting resumed, goes on where it was. One socket records a track at a time.
func (s *Service) OpenTrack(ctx context.Context, id, track string, offset time.Duration, l TrackListener,
) (*Track, error) {
	m, err := s.Recordable(ctx, id, track)
	if err != nil {
		return nil, err
	}

	if offset < 0 || offset >= MaxTrack {
		return nil, ErrTooLong
	}

	t := &Track{
		svc: s, id: id, track: track, opened: time.Now(), done: make(chan struct{}), failure: l.Failed,
	}

	s.mu.Lock()
	if s.closing[id] {
		// The meeting is ending, or has ended: its end took the tracks it finishes, and no new one opens.
		s.mu.Unlock()

		return nil, ErrNotRecording
	}

	if _, open := s.tracks[trackKey(id, track)]; open {
		s.mu.Unlock()

		return nil, ErrBusy
	}

	s.tracks[trackKey(id, track)] = t
	s.mu.Unlock()

	live, err := s.openTrack(ctx, t, m, offset, l)
	if err != nil {
		t.end(ctx)

		return nil, err
	}

	t.mu.Lock()
	if t.ending || t.closed {
		// The meeting ended, or was deleted, while the track opened: it has no audio yet, so nothing is lost.
		t.mu.Unlock()
		live.Close()

		return nil, ErrNotRecording
	}

	t.live = live
	t.mu.Unlock()

	if s.published != nil {
		s.published()
	}

	return t, nil
}

// openTrack opens a track's file and its stream to the provider.
func (s *Service) openTrack(ctx context.Context, t *Track, m meetingstore.Meeting, offset time.Duration,
	l TrackListener,
) (*speech.Live, error) {
	id, track := t.id, t.track

	words, err := s.sentWords(ctx)
	if err != nil {
		return nil, err
	}

	after, heard, err := s.cfg.Store.TrackEnd(ctx, id, track)
	if err != nil {
		return nil, err
	}

	if !heard {
		after = -1
	}

	file, err := os.OpenFile(s.trackPath(id, track), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("keeping the track's audio: %w", err)
	}

	t.mu.Lock()
	if t.ending || t.closed {
		t.mu.Unlock()
		_ = file.Close()

		return nil, ErrNotRecording
	}

	// The track's audio, at its place on the meeting's clock; a byte is two of a sample, kept whole.
	t.file, t.pos = file, offsetBytes(offset)
	t.mu.Unlock()

	// Online, the microphone carries only the owner; everything else is told apart by voice (MemoryOS's openTrack).
	diarize := !(m.Kind == meetingstore.Online && track == meetingstore.TrackMic)

	// The track outlives the request that opened it only as long as its socket; what it keeps is not cut short.
	kept := context.WithoutCancel(ctx)

	return s.cfg.Speech.Live(ctx, speech.LiveRequest{
		Language: m.Language, Speakers: diarize, Terms: words, Offset: offset, After: after,
	}, speech.LiveListener{
		Opened: func(provider, model string) {
			// The meeting says which provider heard it (issue #1732): the one its tracks last streamed to.
			if err := s.cfg.Store.Heard(kept, id, provider, model); err != nil {
				s.cfg.Logger.WarnContext(kept, "keeping who hears a meeting", slog.String("event", "meetings.heard_failed"),
					slog.String("meeting_id", id), slog.String("error", err.Error()))
			}
		},
		Preview: l.Preview,
		Segment: func(seg speech.Segment) {
			line, err := s.cfg.Store.AppendLine(kept, id, track, meetingstore.HeardLine{
				Start: seg.Start, End: seg.End, Speaker: seg.Speaker, Text: seg.Text,
			})
			if err != nil {
				// The meeting was deleted or ended meanwhile: nothing more is kept.
				go t.fail(kept, ErrNotRecording)

				return
			}

			if l.Line != nil {
				l.Line(line)
			}
		},
		Failed: func(err error) { go t.fail(kept, err) },
	})
}

// Done is closed when the track has ended.
func (t *Track) Done() <-chan struct{} { return t.done }

// Append records audio: it is written at its place in the track's file and sent to the provider.
func (t *Track) Append(pcm []byte) error {
	t.mu.Lock()

	if t.ending || t.closed {
		t.mu.Unlock()

		return ErrNotRecording
	}

	if t.pos+int64(len(pcm)) > offsetBytes(MaxTrack) {
		t.mu.Unlock()

		return ErrTooLong
	}

	_, err := t.file.WriteAt(pcm, t.pos)
	t.pos += int64(len(pcm))
	live := t.live
	t.mu.Unlock()

	if err != nil {
		return fmt.Errorf("keeping the track's audio: %w", err)
	}

	return live.Append(pcm)
}

// Finish ends the track after its last words are kept, waiting at most until ctx ends. A track still opening has
// heard nothing yet and ends at once; its opening then closes what it opened.
func (t *Track) Finish(ctx context.Context) {
	if live := t.take(); live != nil {
		live.Finish(ctx)
	}

	t.end(ctx)
}

// Close ends the track at once, the words already final kept.
func (t *Track) Close(ctx context.Context) {
	if live := t.take(); live != nil {
		live.Close()
	}

	t.end(ctx)
}

func (t *Track) fail(ctx context.Context, err error) {
	if live := t.take(); live != nil {
		live.Close()
	}

	if t.end(ctx) && t.failure != nil {
		t.failure(err)
	}
}

// take marks the track ending and gives its stream to the provider to end; nil while the track opens, whose
// opening then closes what it opened, or once it failed to open. Both happen under t.mu, so a stream is either taken
// here or closed by its opening.
func (t *Track) take() *speech.Live {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.ending = true

	return t.live
}

// end closes the track's file, waits for its last words to be kept, records the audio heard on the meetings' key
// and lets another socket record the track; true the first time. Until its words are kept the track stays among the
// meeting's, so the meeting's end waits for them before it is transcribed (the review of #827, finding 2).
func (t *Track) end(ctx context.Context) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()

		return false
	}

	t.closed = true
	live := t.live

	if t.file != nil {
		_ = t.file.Close()
	}
	t.mu.Unlock()

	if live != nil {
		// The stream was finished or closed; what it gave is kept, at most endWait, even when ctx was canceled (the
		// socket dropped). A deadline ctx has is kept: the meeting's end gives its tracks one endWait in all, which
		// their Finish may have used already (the review of #840).
		deadline := time.Now().Add(t.svc.lastWords)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}

		wait, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)

		select {
		case <-live.Done():
		case <-wait.Done():
		}

		cancel()
	}

	t.svc.forget(t)

	// The audio heard is counted as each track closes (MemoryOS's usage when a stream closes), as an upload's is, on
	// each provider that heard some of it (issue #1732); a track that never opened heard none.
	if live != nil {
		for _, u := range live.Usage() {
			t.svc.record(ctx, modelgateway.AudioCall{
				Kind: speech.KindSTT, Provider: u.Provider, Model: u.Model, Audio: u.Audio, Duration: time.Since(t.opened),
			})
		}
	}

	close(t.done)

	return true
}

func (s *Service) forget(t *Track) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.tracks[trackKey(t.id, t.track)] == t {
		delete(s.tracks, trackKey(t.id, t.track))
	}
}

// openTracks are the tracks of a meeting being recorded now, opening ones included.
func (s *Service) openTracks(id string) []*Track {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.tracksOf(id)
}

// tracksOf is openTracks with s.mu held.
func (s *Service) tracksOf(id string) []*Track {
	var out []*Track

	for _, track := range []string{meetingstore.TrackMic, meetingstore.TrackTab} {
		if t, ok := s.tracks[trackKey(id, track)]; ok {
			out = append(out, t)
		}
	}

	return out
}

// End ends a meeting being recorded (MemoryOS MeetingService.end): the tracks still open keep their last words
// first, waiting at most endWait, then the tracks' audio becomes the meeting's recording, and the meeting moves to
// transcribed with its notes to be written, once. Ending one that has ended answers it as it is.
func (s *Service) End(ctx context.Context, id string) (meetingstore.Meeting, error) {
	s.ending.Lock()
	defer s.ending.Unlock()

	m, err := s.cfg.Store.Get(ctx, id)
	if err != nil {
		return meetingstore.Meeting{}, err
	}

	if m.Source != meetingstore.SourceLive {
		return meetingstore.Meeting{}, fmt.Errorf("%w: only a meeting recorded live is ended", ErrInvalid)
	}

	if m.State != meetingstore.Recording {
		return m, nil
	}

	// From here no track opens (OpenTrack refuses a meeting that is closing), so the tracks taken are all there
	// are; a meeting that fails to end can be recorded again.
	s.mu.Lock()
	s.closing[id] = true
	tracks := s.tracksOf(id)
	s.mu.Unlock()

	if _, err := s.end(ctx, id, tracks); err != nil {
		s.mu.Lock()
		delete(s.closing, id)
		s.mu.Unlock()

		return meetingstore.Meeting{}, err
	}

	return s.cfg.Store.Get(ctx, id)
}

// end finishes a meeting's tracks, keeps their audio as its recording and ends it; true when this call ended it.
func (s *Service) end(ctx context.Context, id string, tracks []*Track) (bool, error) {
	finishing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lastWords)

	var wg sync.WaitGroup
	for _, t := range tracks {
		wg.Go(func() { t.Finish(finishing) })
	}

	wg.Wait()
	cancel()

	size, duration, err := mix(s.path(id), s.trackPaths(id))
	if err != nil {
		return false, fmt.Errorf("keeping the recording: %w", err)
	}

	// Who heard it is what its tracks' streams said (Track's Opened); Soniox, as before issue #1732, when none opened.
	ended, err := s.cfg.Store.EndLive(ctx, id, meetingstore.Ended{
		Size: size, Duration: duration, Provider: speech.ProviderSoniox, Model: speech.SonioxRealtimeModel,
	})
	if err != nil {
		return false, err
	}

	if ended {
		s.removeTracks(id)
		s.cfg.Logger.InfoContext(ctx, "a live meeting ended", slog.String("event", "meetings.live_ended"),
			slog.String("meeting_id", id), slog.Duration("recorded", duration))
	}

	return ended, nil
}

// recorded is how much of a meeting being recorded is kept: its longest track.
func (s *Service) recorded(id string) time.Duration {
	var longest int64

	for _, p := range s.trackPaths(id) {
		if info, err := os.Stat(p); err == nil {
			longest = max(longest, info.Size())
		}
	}

	return time.Duration(longest/2) * time.Second / speech.LiveSampleRate
}

// withRecorded gives a meeting being recorded the length kept so far, where a resumed recording goes on.
func (s *Service) withRecorded(m meetingstore.Meeting) meetingstore.Meeting {
	if m.State == meetingstore.Recording {
		m.Duration = s.recorded(m.ID)
	}

	return m
}

func (s *Service) trackPath(id, track string) string {
	return filepath.Join(s.cfg.Dir, filepath.Base(id)+"."+track+".pcm")
}

func (s *Service) trackPaths(id string) []string {
	return []string{s.trackPath(id, meetingstore.TrackMic), s.trackPath(id, meetingstore.TrackTab)}
}

func (s *Service) removeTracks(id string) {
	for _, p := range s.trackPaths(id) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.cfg.Logger.Warn("removing a track's audio", slog.String("event", "meetings.track_remove_failed"),
				slog.String("meeting_id", id), slog.String("error", err.Error()))
		}
	}
}

// offsetBytes is where a time on the meeting's clock is in a track's file, on a whole sample.
func offsetBytes(d time.Duration) int64 {
	return int64(d/time.Millisecond) * speech.LiveBytesPerSecond / 1000 &^ 1
}
