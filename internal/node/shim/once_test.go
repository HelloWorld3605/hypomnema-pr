package shim

import (
	"bytes"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type syncBuf struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuf) lines() []string {
	s := strings.TrimSuffix(b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestInputLineOnceDeduplicatesByKey(t *testing.T) {
	t.Parallel()

	var buf syncBuf
	in := &input{w: &buf}

	in.lineOnce("k1", []byte(`{"id":1}`))
	in.lineOnce("k1", []byte(`{"id":1}`))
	in.lineOnce("k2", []byte(`{"id":2}`))
	in.lineOnce("", []byte(`{"id":3}`))
	in.lineOnce("", []byte(`{"id":3}`))

	assert.Equal(t, "{\"id\":1}\n{\"id\":2}\n{\"id\":3}\n{\"id\":3}\n", buf.String())

	in.line([]byte(CloseLine))
	in.lineOnce("k3", []byte(`{"id":4}`))
	assert.Equal(t, "{\"id\":1}\n{\"id\":2}\n{\"id\":3}\n{\"id\":3}\n", buf.String())
}

func TestSendOnceDeduplicatesAcrossSocketConnections(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, SocketFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	var buf syncBuf
	in := &input{w: &buf}
	stopping := make(chan string, 1)
	go accept(ln, in, stopping)

	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:1", []byte(`{"jsonrpc":"2.0","id":1000}`)))
	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:1", []byte(`{"jsonrpc":"2.0","id":1000}`)))
	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:2", []byte(`{"jsonrpc":"2.0","id":1001}`)))
	require.NoError(t, Send(t.Context(), dir, []byte(`{"jsonrpc":"2.0","id":1002}`)))

	require.Eventually(t, func() bool {
		return len(buf.lines()) == 3
	}, 5*time.Second, 10*time.Millisecond)
	assert.ElementsMatch(t, []string{
		`{"jsonrpc":"2.0","id":1000}`,
		`{"jsonrpc":"2.0","id":1001}`,
		`{"jsonrpc":"2.0","id":1002}`,
	}, buf.lines())
}
