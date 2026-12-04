package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type captureTurn struct {
	lines []string
}

func (c *captureTurn) Line(_ context.Context, _ *Worker, line []byte) {
	c.lines = append(c.lines, string(line))
}

func (c *captureTurn) Interrupt() []byte                         { return nil }
func (c *captureTurn) Result() Result                            { return Result{} }
func (c *captureTurn) Outcome(nodeproto.Exit) nodeproto.Finished { return nodeproto.Finished{} }
func (c *captureTurn) State() []byte                             { return nil }

func TestStderrBounded(t *testing.T) {
	t.Run("missing file returns empty", func(t *testing.T) {
		assert.Empty(t, stderr(t.TempDir()))
	})

	t.Run("small file returns full content", func(t *testing.T) {
		dir := t.TempDir()
		want := "fatal: something broke\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, shim.StderrFile), []byte(want), 0o600))

		assert.Equal(t, want, stderr(dir))
	})

	t.Run("exact limit returns full content", func(t *testing.T) {
		dir := t.TempDir()
		want := strings.Repeat("x", maxStderrBytes)
		require.NoError(t, os.WriteFile(filepath.Join(dir, shim.StderrFile), []byte(want), 0o600))

		got := stderr(dir)
		assert.Len(t, got, maxStderrBytes)
		assert.Equal(t, want, got)
	})

	t.Run("oversized file returns only last 64 KiB", func(t *testing.T) {
		dir := t.TempDir()
		prefix := strings.Repeat("A", 10<<10)
		tailMarker := "tail-marker-end\n"
		middle := strings.Repeat("B", maxStderrBytes-len(tailMarker))
		content := prefix + middle + tailMarker
		require.NoError(t, os.WriteFile(filepath.Join(dir, shim.StderrFile), []byte(content), 0o600))

		got := stderr(dir)
		assert.Len(t, got, maxStderrBytes)
		assert.Equal(t, middle+tailMarker, got)
		assert.NotContains(t, got, "A")
	})
}

func TestReadFrom(t *testing.T) {
	t.Run("missing journal returns zero without error", func(t *testing.T) {
		turn := &captureTurn{}
		w := &Worker{dir: t.TempDir(), turn: turn}

		n, err := readFrom(t.Context(), w, 0, false)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Empty(t, turn.lines)
	})

	t.Run("growing, idle, partial, and truncated journal", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, shim.JournalFile)
		turn := &captureTurn{}
		w := &Worker{dir: dir, turn: turn}

		// Write two complete lines and one partial line.
		require.NoError(t, os.WriteFile(path, []byte("line1\nline2\npartial"), 0o600))

		n, err := readFrom(t.Context(), w, 0, false)
		require.NoError(t, err)
		assert.Equal(t, int64(len("line1\nline2\n")), n)
		assert.Equal(t, []string{"line1\n", "line2\n"}, turn.lines)

		offset := n

		// Partial line still incomplete: no new complete line consumed.
		n, err = readFrom(t.Context(), w, offset, false)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Len(t, turn.lines, 2)

		// Finish the partial line.
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // test temp file
		require.NoError(t, err)
		_, err = f.WriteString("-done\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())

		n, err = readFrom(t.Context(), w, offset, false)
		require.NoError(t, err)
		assert.Equal(t, int64(len("partial-done\n")), n)
		assert.Equal(t, []string{"line1\n", "line2\n", "partial-done\n"}, turn.lines)

		offset += n

		// Idle at EOF (size == offset): returns 0, nil.
		n, err = readFrom(t.Context(), w, offset, false)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Len(t, turn.lines, 3)

		// Truncated below offset (size < offset): returns 0, nil without error.
		require.NoError(t, os.Truncate(path, 2))
		n, err = readFrom(t.Context(), w, offset, false)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Len(t, turn.lines, 3)
	})

	t.Run("batch caps lines read per call", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, shim.JournalFile)

		var sb strings.Builder
		for i := range 140 {
			fmt.Fprintf(&sb, "line-%d\n", i)
		}
		require.NoError(t, os.WriteFile(path, []byte(sb.String()), 0o600))

		turn := &captureTurn{}
		w := &Worker{dir: dir, turn: turn}

		n1, err := readFrom(t.Context(), w, 0, true)
		require.NoError(t, err)
		assert.Len(t, turn.lines, 128)

		n2, err := readFrom(t.Context(), w, n1, true)
		require.NoError(t, err)
		assert.Len(t, turn.lines, 140)
		assert.Equal(t, int64(sb.Len()), n1+n2)
	})
}

func BenchmarkReadFromIdle(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, shim.JournalFile)
	content := []byte("line1\nline2\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		b.Fatal(err)
	}

	w := &Worker{dir: dir, turn: &captureTurn{}}
	offset := int64(len(content))
	ctx := b.Context()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		n, err := readFrom(ctx, w, offset, false)
		if err != nil || n != 0 {
			b.Fatalf("got n=%d err=%v", n, err)
		}
	}
}
