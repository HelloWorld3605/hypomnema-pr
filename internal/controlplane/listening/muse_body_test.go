package listening_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
)

// failingBody gives a page's start, then fails as a reset connection does.
type failingBody struct{ r io.Reader }

func (b *failingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, errors.New("connection reset by peer")
	}

	return n, err
}

func (b *failingBody) Close() error { return nil }

// Issue #1351 (CodeRabbit on PR #1325, verify.go:346): a page whose body fails after its metadata, before the rest
// (a sign-in form) arrives, is not read: the post stays unchecked, never verified from the metadata alone.
func TestMuseAPageWhoseBodyFailsIsNotChecked(t *testing.T) {
	t.Parallel()

	a := threadsURL("minhtiensg", codeNov4)
	start := `<html><head><meta property="og:url" content="` + a + `" /><meta property="og:description" ` +
		`content="Bài A về VETC" /></head><body>` + threadsTime(a)
	client := &http.Client{Transport: museRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}},
			Body: &failingBody{strings.NewReader(start)}, Request: r}, nil
	})}

	m := &fakeMuse{answer: func(int, muse.Question) (muse.Result, error) {
		return answeredWith(block(1, a, "@minhtiensg", "@minhtiensg", "2026-11-04", "caption", "Bài A về VETC",
			"none")), nil
	}}

	c := newClock()
	svc := listening.New(listening.Config{Platforms: listening.MuseSources(m, client), Now: c.Now})

	got, err := svc.Search(t.Context(), plan([]string{listening.SourceThreads}, "VETC"), listening.Caller{})
	require.NoError(t, err)
	assert.Empty(t, got.Items)
	require.NotEmpty(t, got.Unverified)
	assert.Contains(t, got.Unverified[0].Check, "not checked")
}
