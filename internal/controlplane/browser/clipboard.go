package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// A page's own Copy button (issue #1375). A button that writes with
// navigator.clipboard.writeText fires no event a script of the engine's could
// see (copy.go): the text lands only on Chrome's clipboard, which every tab
// shares. So, as neko gives the clipboard's changes to the user in control
// alone (m1k1o/neko server/internal/websocket/manager.go:166-182), after the
// owner's own click in a tab he controls the clipboard is read, and given to
// his view when it changed during the click (view.go). It is read the way
// agent-browser's `clipboard read` reads it (cli/src/native/actions.rs:9998,
// navigator.clipboard.readText), but in a page of the engine's own, so that
// no site the browser visits ever gains the right to read the clipboard: a
// browser context of the sidecar's, which Chrome removes with the sidecar's
// connection, holding one background page at clipboardOrigin, an https
// address no site can have (.invalid never resolves), which DevTools serves
// itself (Fetch), so that nothing reaches the network or the egress gate.
// Only that origin, in that context, is granted clipboard reads. The page
// keeps the focus emulated, which reading needs; the agents' pages keep
// theirs (tried on Chrome 158, 2026-11-29). Choosing the reader, the context
// and the origin is the owner's (2026-11-29): no reference reads a shared
// clipboard on a viewer's behalf beside other users' tabs.

const (
	// clipboardOrigin is the reader page's address.
	clipboardOrigin = "https://clipboard.hypomnema.invalid"
	// clipboardPage is what DevTools serves the reader for any request to its origin.
	clipboardPage = "<!doctype html><title>clipboard</title>"
)

// errNoReader reports a reader page that could not be made or that is gone.
var errNoReader = errors.New("the clipboard's reader page is not open")

// reader is the sidecar's page that reads the clipboard; made at its first
// read, and again after a read failed.
type reader struct {
	// making is held while the page is made, so that two views make one.
	making sync.Mutex

	mu      sync.Mutex
	session string
	context string
}

// served answers the reader page's requests: DevTools paused them (Fetch), and
// they are fulfilled with the blank page. Called on the connection's own
// goroutine, so the answer is not waited for.
func (r *reader) served(life context.Context, c *cdpConn, ev cdpEvent) {
	r.mu.Lock()
	ours := r.session != "" && ev.SessionID == r.session
	r.mu.Unlock()

	var paused struct {
		RequestID string `json:"requestId"`
	}

	if !ours || json.Unmarshal(ev.Params, &paused) != nil || paused.RequestID == "" {
		return
	}

	ctx, cancel := context.WithTimeout(life, copyWait)
	defer cancel()

	_, _ = c.start(ctx, "Fetch.fulfillRequest", map[string]any{
		"requestId": paused.RequestID, "responseCode": 200,
		"responseHeaders": []map[string]string{
			{"name": "Content-Type", "value": "text/html; charset=utf-8"}, {"name": "Cache-Control", "value": "no-store"},
		},
		"body": base64.StdEncoding.EncodeToString([]byte(clipboardPage)),
	}, ev.SessionID)
}

// clipboard reads Chrome's clipboard, the one every tab shares, as text.
func (s *sidecar) clipboard(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, copyWait)
	defer cancel()

	session, err := s.readerSession(ctx)
	if err != nil {
		return "", err
	}

	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}

	err = s.conn.send(ctx, "Runtime.evaluate", map[string]any{
		"expression": "navigator.clipboard.readText()", "awaitPromise": true, "returnByValue": true,
	}, session, &out)

	text, ok := out.Result.Value.(string)
	if err != nil || !ok || len(out.ExceptionDetails) > 0 {
		// Made again at the next read: the page may have gone.
		s.dropReader(ctx, session)

		return "", errNoReader
	}

	return cut(text, copyTextLimit), nil
}

// readerSession is the reader page's session, made when there is none.
func (s *sidecar) readerSession(ctx context.Context) (string, error) {
	s.reader.making.Lock()
	defer s.reader.making.Unlock()

	s.reader.mu.Lock()
	session := s.reader.session
	s.reader.mu.Unlock()

	if session != "" {
		return session, nil
	}

	var made struct {
		BrowserContextID string `json:"browserContextId"`
	}

	if err := s.conn.send(ctx, "Target.createBrowserContext", map[string]any{"disposeOnDetach": true}, "",
		&made); err != nil {
		return "", errors.Join(errNoReader, err)
	}

	var target struct {
		TargetID string `json:"targetId"`
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}

	err := s.conn.send(ctx, "Browser.grantPermissions", map[string]any{
		"permissions": []string{"clipboardReadWrite"}, "origin": clipboardOrigin,
		"browserContextId": made.BrowserContextID,
	}, "", nil)
	if err == nil {
		err = s.conn.send(ctx, "Target.createTarget", map[string]any{
			"url": "about:blank", "browserContextId": made.BrowserContextID, "background": true,
		}, "", &target)
	}

	if err == nil {
		err = s.conn.send(ctx, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true},
			"", &attached)
	}

	if err == nil {
		// Its requests are answered from here on (served).
		s.reader.mu.Lock()
		s.reader.session, s.reader.context = attached.SessionID, made.BrowserContextID
		s.reader.mu.Unlock()

		for _, step := range []struct {
			method string
			params map[string]any
		}{
			{"Fetch.enable", map[string]any{"patterns": []map[string]string{{"urlPattern": clipboardOrigin + "/*"}}}},
			{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
			{"Page.navigate", map[string]any{"url": clipboardOrigin + "/"}},
		} {
			if err = s.conn.send(ctx, step.method, step.params, attached.SessionID, nil); err != nil {
				break
			}
		}
	}

	if err != nil {
		s.reader.mu.Lock()
		s.reader.session = ""
		s.reader.mu.Unlock()

		_ = s.conn.send(ctx, "Target.disposeBrowserContext", map[string]any{"browserContextId": made.BrowserContextID},
			"", nil)

		return "", errors.Join(errNoReader, err)
	}

	return attached.SessionID, nil
}

// dropReader closes the reader page whose read failed, with its context.
func (s *sidecar) dropReader(ctx context.Context, session string) {
	s.reader.mu.Lock()
	ours := s.reader.session == session
	browserContext := s.reader.context

	if ours {
		s.reader.session, s.reader.context = "", ""
	}
	s.reader.mu.Unlock()

	if !ours || browserContext == "" {
		return
	}

	// Closed even when the read that failed ran out of time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWait)
	defer cancel()

	_ = s.conn.send(ctx, "Target.disposeBrowserContext", map[string]any{"browserContextId": browserContext}, "", nil)
}

// copyClickWait is how long after the owner's click a change of the clipboard
// is his, and copyClickPoll how often it is read meanwhile: a page's Copy
// button writes as it is clicked, or a moment after.
const (
	copyClickWait = time.Second
	copyClickPoll = 100 * time.Millisecond
)
