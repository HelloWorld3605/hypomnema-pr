package listening_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// Review round 3 of PR #1321: each finding's probe, failing before its fix.

// hostsTo is a client whose requests for named hosts go to test servers, as the real hosts would answer.
func hostsTo(servers map[string]string) *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		base, ok := servers[r.URL.Hostname()]
		if !ok {
			return nil, &url.Error{Op: "dial", URL: r.URL.String(), Err: io.ErrUnexpectedEOF}
		}

		to, _ := url.Parse(base)
		out := r.Clone(r.Context())
		out.URL.Scheme, out.URL.Host, out.Host = to.Scheme, to.Host, ""

		return http.DefaultTransport.RoundTrip(out)
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// P2: yt-dlp that prints one video's metadata, then fails 429 on the next, has met the block: the search keeps the
// video, reads no captions or comments, asks no recent uploads, and the backend rests (last30days
// youtube_yt.py:1049-1054 and 967-972: the block is recorded even when stdout has videos).
func TestRoundThreeYouTubeBlockWithPartialOutput(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		runs [][]string
	)

	run := func(_ context.Context, args ...string) ([]byte, string, error) {
		mu.Lock()
		runs = append(runs, args)
		mu.Unlock()

		switch {
		case slices.Contains(args, "--flat-playlist"):
			return []byte("{\"id\": \"new1\", \"ie_key\": \"Youtube\"}\n{\"id\": \"new2\", \"ie_key\": \"Youtube\"}"), "", nil
		case slices.Contains(args, "--no-download"):
			return []byte(video("new1", "VETC tháng này", 2, 500, 10, 2)),
				"ERROR: [youtube] new2: HTTP Error 429: Too Many Requests", &exec.ExitError{}
		default:
			return []byte(`{"comments": []}`), "", nil
		}
	}

	s := keyless(newClock(), listening.Endpoints{YtDlp: run})

	a := one(t, s, listening.SourceYouTube, "VETC")

	cov := coverageOf(t, a, listening.SourceYouTube)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeRateLimited, cov.Code)
	assert.Contains(t, byNative(a.Items), "new1", "the video printed before the block is kept")

	mu.Lock()
	first := len(runs)
	assert.Equal(t, 2, first, "only the listing and the metadata read: no recent uploads, captions or comments")
	mu.Unlock()

	one(t, s, listening.SourceYouTube, "VETC")

	mu.Lock()
	defer mu.Unlock()

	assert.Len(t, runs, first, "the backend rests: the next search runs no yt-dlp")
}

// Review round 4 of PR #1321: a block met after yt-dlp printed something is still the stream's failure and rests the
// backend when the window leaves no video, or when only a channel was printed: not_read with its rest, and the next
// search runs no yt-dlp (registry.go's failure path; last30days youtube_yt.py:1049-1054).
func TestRoundFourYouTubeBlockWithNothingLeftRests(t *testing.T) {
	t.Parallel()

	for name, printed := range map[string]map[string]string{
		"an old video": {
			"list": `{"id": "old1", "ie_key": "Youtube"}` + "\n" + `{"id": "old2", "ie_key": "Youtube"}`,
			"read": video("old1", "VETC năm ngoái", 60, 500, 10, 2),
		},
		"only a channel": {"list": `{"id": "UCvetc", "ie_key": "YoutubeTab", "_type": "url"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				mu   sync.Mutex
				runs int
			)

			run := func(_ context.Context, args ...string) ([]byte, string, error) {
				mu.Lock()
				runs++
				mu.Unlock()

				blocked := "ERROR: [youtube] old2: HTTP Error 429: Too Many Requests"

				switch {
				case slices.Contains(args, "--flat-playlist") && printed["read"] == "":
					return []byte(printed["list"]), blocked, &exec.ExitError{}
				case slices.Contains(args, "--flat-playlist"):
					return []byte(printed["list"]), "", nil
				case slices.Contains(args, "--no-download"):
					return []byte(printed["read"]), blocked, &exec.ExitError{}
				default:
					return []byte(`{"comments": []}`), "", nil
				}
			}

			s := keyless(newClock(), listening.Endpoints{YtDlp: run})

			a := one(t, s, listening.SourceYouTube, "VETC")

			cov := coverageOf(t, a, listening.SourceYouTube)
			assert.Equal(t, listening.StateNotRead, cov.State)
			assert.Equal(t, listening.CodeRateLimited, cov.Code)
			assert.NotEmpty(t, cov.Streams[0].Tried[0].Until, "the backend rests")

			mu.Lock()
			first := runs
			mu.Unlock()

			one(t, s, listening.SourceYouTube, "VETC")

			mu.Lock()
			defer mu.Unlock()

			assert.Equal(t, first, runs, "the next search runs no yt-dlp")
		})
	}
}
