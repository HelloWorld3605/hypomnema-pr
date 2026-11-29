//go:build unix

package browser

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realPage is a page with a text, a field, a Copy button of each kind and a
// frame of another site (localhost is another site than 127.0.0.1).
const realPage = `<!doctype html><html><body>
<p><span id="s">SECRET-KEY-123</span></p>
<input id="i" value="field-value-456">
<button style="position:absolute;left:10px;top:100px;width:120px;height:40px"
  onclick="navigator.clipboard.writeText('BUTTON-WRITETEXT').then(() => document.title = 'written')">writeText</button>
<button style="position:absolute;left:200px;top:100px;width:120px;height:40px"
  onclick="const t = document.createElement('textarea'); t.value = 'BUTTON-EXEC'; document.body.appendChild(t);
    t.select(); document.title = 'exec ' + document.execCommand('copy'); t.remove()">execCommand</button>
<iframe src="http://localhost:PORT/frame" style="position:absolute;left:10px;top:200px;width:400px;height:100px">
</iframe></body></html>`

// The copy world and the clipboard's reader on a real Chrome (issue #1375):
// run with HYPOMNEMA_TEST_CHROME set to a Chrome for Testing binary, and a
// short TMPDIR, which Chrome's socket needs. CI does not run it.
func TestCopyingOutOfARealChrome(t *testing.T) {
	binary := os.Getenv("HYPOMNEMA_TEST_CHROME")
	if binary == "" {
		t.Skip("HYPOMNEMA_TEST_CHROME names no Chrome")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	_, port, _ := net.SplitHostPort(listener.Addr().String())
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")

		if r.URL.Path == "/frame" {
			_, _ = w.Write([]byte(`<!doctype html><span id="fs">FRAME-TEXT-789</span>`))

			return
		}

		_, _ = w.Write([]byte(strings.ReplaceAll(realPage, "PORT", port)))
	}))
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)

	// Chrome's helpers may still write to its profile as it ends: removed as far as it goes.
	profile, err := os.MkdirTemp("", "chrome-") //nolint:usetesting // t.TempDir fails on what Chrome still writes.
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(profile) })

	//nolint:gosec // The test's own Chrome.
	chrome := exec.CommandContext(ctx, binary, "--headless=new", "--no-sandbox", "--remote-debugging-port=0",
		"--user-data-dir="+profile, "about:blank")
	require.NoError(t, chrome.Start())

	exited := make(chan struct{})

	go func() {
		_ = chrome.Wait()

		close(exited)
	}()

	t.Cleanup(func() {
		_ = chrome.Process.Kill()
		<-exited
	})

	address, err := devToolsAddress(ctx, profile, exited)
	require.NoError(t, err)

	var id chromeIdentity

	require.NoError(t, json.Unmarshal([]byte(keptIdentity), &id))

	car, err := startSidecar(ctx, address, id, "en-US,en")
	require.NoError(t, err)
	t.Cleanup(car.close)

	// The agent: a connection of its own to its tab, as agent-browser has.
	agent, err := dialCDP(ctx, address, nil)
	require.NoError(t, err)
	t.Cleanup(agent.close)

	var created struct {
		TargetID string `json:"targetId"`
	}

	require.NoError(t, agent.send(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, "", &created))

	var attached struct {
		SessionID string `json:"sessionId"`
	}

	require.NoError(t, agent.send(ctx, "Target.attachToTarget",
		map[string]any{"targetId": created.TargetID, "flatten": true}, "", &attached))

	tab := attached.SessionID
	require.NoError(t, agent.send(ctx, "Page.navigate", map[string]any{"url": srv.URL + "/"}, tab, nil))

	evaluate := func(c *cdpConn, session, expression string) string {
		var out struct {
			Result struct {
				Value any `json:"value"`
			} `json:"result"`
		}

		require.NoError(t, c.send(ctx, "Runtime.evaluate", map[string]any{
			"expression": expression, "returnByValue": true, "awaitPromise": true,
		}, session, &out))

		text, _ := out.Result.Value.(string)

		return text
	}

	var frame string

	require.Eventually(t, func() bool {
		page, ok := car.targets.page(created.TargetID)
		if !ok {
			return false
		}

		tree := car.targets.tree(page)
		if len(tree) == 2 {
			frame = tree[1]
		}

		return frame != "" && evaluate(agent, tab, "document.readyState") == "complete"
	}, 30*time.Second, 100*time.Millisecond, "the tab and its frame are attached")

	assert.Equal(t, "undefined", evaluate(agent, tab, "typeof __hypomnemaTakeCopy"),
		"the page's own world cannot see the copy world")

	key := func(name string, modifiers int, command string) map[string]any {
		return map[string]any{
			"type": "rawKeyDown", "key": name, "code": "Key" + strings.ToUpper(name),
			"windowsVirtualKeyCode": int(strings.ToUpper(name)[0]), "modifiers": modifiers, "commands": []string{command},
		}
	}

	ownersKey := func(k map[string]any) string {
		text, dispatched, err := car.copyKey(ctx, created.TargetID, k)
		require.NoError(t, err)
		require.True(t, dispatched)

		return text
	}

	selectSpan := "(() => { const r = document.createRange(); r.selectNodeContents(document.getElementById('s'));" +
		" getSelection().removeAllRanges(); getSelection().addRange(r); return '' })()"

	evaluate(agent, tab, selectSpan)
	assert.Equal(t, "SECRET-KEY-123", ownersKey(key("c", 2, "copy")), "Ctrl+C")
	assert.Equal(t, "SECRET-KEY-123", ownersKey(key("c", 4, "copy")), "Cmd+C")

	evaluate(agent, tab,
		"(() => { const i = document.getElementById('i'); i.focus(); i.setSelectionRange(6, 11); return '' })()")
	assert.Equal(t, "value", ownersKey(key("x", 2, "cut")), "Ctrl+X in a field")

	// The agent copies in the page; the owner's key in it with nothing selected gives nothing.
	evaluate(agent, tab, selectSpan)
	require.NoError(t, agent.send(ctx, "Input.dispatchKeyEvent", key("c", 2, "copy"), tab, nil))
	evaluate(agent, tab, "(() => { document.activeElement.blur(); getSelection().removeAllRanges(); return '' })()")
	assert.Empty(t, ownersKey(key("c", 2, "copy")), "the agent's copy is not the owner's")

	// A frame of another site.
	click := func(x, y float64) {
		for _, kind := range []string{"mousePressed", "mouseReleased"} {
			require.NoError(t, agent.send(ctx, "Input.dispatchMouseEvent", map[string]any{
				"type": kind, "x": x, "y": y, "button": "left", "clickCount": 1,
			}, tab, nil))
		}
	}

	click(60, 220)
	require.NoError(t, car.conn.send(ctx, "Runtime.evaluate", map[string]any{
		"expression": "(() => { const r = document.createRange(); r.selectNodeContents(document.getElementById('fs'));" +
			" getSelection().removeAllRanges(); getSelection().addRange(r) })()",
	}, frame, nil))
	assert.Equal(t, "FRAME-TEXT-789", ownersKey(key("c", 2, "copy")), "a frame of another site")

	// Copy buttons, read by the engine's own page.
	before, err := car.clipboard(ctx)
	require.NoError(t, err)

	for _, button := range []struct {
		x    float64
		text string
	}{{70, "BUTTON-WRITETEXT"}, {260, "BUTTON-EXEC"}} {
		click(button.x, 120)
		require.Eventually(t, func() bool {
			now, err := car.clipboard(ctx)

			return err == nil && now != before && now == button.text
		}, 5*time.Second, 50*time.Millisecond, button.text)

		before = button.text
	}

	assert.Contains(t, evaluate(agent, tab, "navigator.clipboard.readText().then(t => 'read', e => String(e))"),
		"NotAllowedError", "the visited page may not read the clipboard")
	assert.Equal(t, "visible true", evaluate(agent, tab, "document.visibilityState + ' ' + document.hasFocus()"),
		"the reader page leaves the agent's tab its focus")
}
