package modelgateway

import (
	"bufio"
	"bytes"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSSEScannerBufPoolReuse(t *testing.T) {
	prev := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(prev) })

	bp1 := getSSEScannerBuf()
	require.Empty(t, *bp1)
	require.Equal(t, sseScannerBufSize, cap(*bp1))

	// Under -race, sync.Pool.Put intentionally drops ~25% of entries at random, so retry a few
	// times to verify pooling deterministically without flaking under the race detector.
	var reused bool
	for range 64 {
		*bp1 = append(*bp1, "stale-bytes"...)
		putSSEScannerBuf(bp1)

		bp2 := getSSEScannerBuf()
		require.Empty(t, *bp2)
		require.Equal(t, sseScannerBufSize, cap(*bp2))
		if bp2 == bp1 {
			reused = true
			putSSEScannerBuf(bp2)

			break
		}
		putSSEScannerBuf(bp2)
	}
	require.True(t, reused, "expected pooled buffer to be reused")
}

func TestSSEScannerBufPoolDropsOversizedAndUndersized(t *testing.T) {
	prev := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(prev) })

	putSSEScannerBuf(nil)

	big := make([]byte, 0, 256<<10)
	putSSEScannerBuf(&big)

	got := getSSEScannerBuf()
	require.Equal(t, sseScannerBufSize, cap(*got))
	putSSEScannerBuf(got)

	small := make([]byte, 0, 1024)
	putSSEScannerBuf(&small)

	got = getSSEScannerBuf()
	require.Equal(t, sseScannerBufSize, cap(*got))
	putSSEScannerBuf(got)
}

func TestSSEScannerBufPoolZeroDataLeakage(t *testing.T) {
	prev := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(prev) })

	secret := "data: secret-tenant-A-" + strings.Repeat("X", 4096)

	bp1 := getSSEScannerBuf()
	s1 := bufio.NewScanner(strings.NewReader(secret + "\n"))
	s1.Buffer(*bp1, maxEventBytes)
	require.True(t, s1.Scan())
	require.Equal(t, secret, s1.Text())
	require.False(t, s1.Scan())
	require.NoError(t, s1.Err())

	// Re-acquire the exact same pooled buffer (retrying for -race's random sync.Pool.Put drops)
	// so the second scan is guaranteed to run over the backing array that held secret.
	var bp2 *[]byte
	for range 64 {
		putSSEScannerBuf(bp1)
		cand := getSSEScannerBuf()
		if cand == bp1 {
			bp2 = cand

			break
		}
		putSSEScannerBuf(cand)
	}
	require.Same(t, bp1, bp2)

	s2 := bufio.NewScanner(strings.NewReader("data: tenant-B\n"))
	s2.Buffer(*bp2, maxEventBytes)
	require.True(t, s2.Scan())
	require.Equal(t, "data: tenant-B", s2.Text())
	require.False(t, s2.Scan())
	require.NoError(t, s2.Err())
	putSSEScannerBuf(bp2)

	// A line larger than 64 KiB makes bufio.Scanner allocate its own larger slice, leaving the
	// pooled 64 KiB buffer untouched and safe to return.
	oversized := "data: " + strings.Repeat("Y", 100<<10)
	bp3 := getSSEScannerBuf()
	s3 := bufio.NewScanner(strings.NewReader(oversized + "\n"))
	s3.Buffer(*bp3, maxEventBytes)
	require.True(t, s3.Scan())
	require.Equal(t, oversized, s3.Text())
	require.False(t, s3.Scan())
	require.NoError(t, s3.Err())
	require.Equal(t, sseScannerBufSize, cap(*bp3))
	putSSEScannerBuf(bp3)
}

func BenchmarkSSEScannerBufPool(b *testing.B) {
	payload := []byte("data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	var r bytes.Reader

	b.ReportAllocs()
	for b.Loop() {
		r.Reset(payload)
		bp := getSSEScannerBuf()
		s := bufio.NewScanner(&r)
		s.Buffer(*bp, maxEventBytes)
		for s.Scan() {
		}
		putSSEScannerBuf(bp)
	}
}
