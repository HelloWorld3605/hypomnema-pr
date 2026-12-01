//go:build unix

package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// copyChrome stands for a Chrome with one agent's tab open, as the sidecar's
// connection sees it: the tab is the page session "page-1", with a frame of
// its own process ("child") beside its main frame, and a frame of another
// site in a session of its own ("frame-1", frame "oopif"). Each frame has a
// selection and what the copy world kept of its last copy key; a copy or cut
// key dispatched on the tab with Chrome's editing command keeps the selection
// of the frame that has the focus, as the world's script does
// (copyScript), and the world gives it once.
type copyChrome struct {
	*fakeChrome

	target string

	state    sync.Mutex
	selected map[string]string
	copied   map[string]string
	focused  string
	worlds   map[int]string
	// board is Chrome's clipboard, which every tab shares; served is closed once DevTools served the reader page.
	board  string
	served chan struct{}
}

func newCopyChrome(target string) *copyChrome {
	c := &copyChrome{
		fakeChrome: &fakeChrome{push: make(chan string, 8)}, target: target,
		selected: map[string]string{}, copied: map[string]string{}, focused: "main", worlds: map[int]string{},
		served: make(chan struct{}),
	}
	c.withParams = c.answer

	return c
}

func (c *copyChrome) answer(method, session string, params json.RawMessage) (string, []string) {
	c.state.Lock()
	defer c.state.Unlock()

	switch {
	case method == "Target.createBrowserContext":
		return `{"browserContextId":"ctx-1"}`, nil
	case method == "Target.createTarget":
		return `{"targetId":"reader"}`, nil
	case method == "Target.attachToTarget":
		return `{"sessionId":"reader-1"}`, nil
	case method == "Page.navigate" && session == "reader-1":
		// As Chrome, the navigation is answered once it committed: after its request was served (review of PR #1387).
		c.state.Unlock()
		c.push <- `{"method":"Fetch.requestPaused","sessionId":"reader-1","params":{"requestId":"r-1"}}`

		select {
		case <-c.served:
		case <-time.After(5 * time.Second):
			// Never served: a navigation that reports success here would hide a missing fulfill (issue #1392).
			c.state.Lock()

			return `!navigation timed out before its request was served`, nil
		}

		c.state.Lock()

		return `{}`, nil
	case method == "Fetch.fulfillRequest" && session == "reader-1":
		// DevTools takes a while to serve the page (review of PR #1387: CI read it before it was served).
		c.state.Unlock()
		time.Sleep(100 * time.Millisecond)
		c.state.Lock()

		select {
		case <-c.served:
		default:
			close(c.served)
		}
	case method == "Runtime.evaluate" && session == "reader-1":
		select {
		case <-c.served:
		default:
			return `{"result":{"type":"object"},"exceptionDetails":{"text":"no page"}}`, nil
		}

		if len(c.board) > copyTextLimit {
			// A text over the limit is read slowly: under -race on a busy runner, 1 MiB took 1.2 s to encode,
			// send and decode, more than the click's second (issue #1428).
			c.state.Unlock()
			time.Sleep(copyClickWait + 200*time.Millisecond)
			c.state.Lock()
		}

		raw, _ := json.Marshal(c.board) //nolint:errchkjson // A string.

		return `{"result":{"type":"string","value":` + string(raw) + `}}`, nil
	case method == "Target.setAutoAttach" && session == "":
		return `{}`, []string{`{"method":"Target.attachedToTarget","params":{"sessionId":"page-1","targetInfo":` +
			`{"type":"page","targetId":"` + c.target + `"},"waitingForDebugger":true}}`}
	case method == "Target.setAutoAttach" && session == "page-1":
		return `{}`, []string{`{"method":"Target.attachedToTarget","sessionId":"page-1","params":{"sessionId":` +
			`"frame-1","targetInfo":{"type":"iframe","targetId":"F-1"},"waitingForDebugger":true}}`}
	case method == "Page.getFrameTree" && session == "page-1":
		return `{"frameTree":{"frame":{"id":"main"},"childFrames":[{"frame":{"id":"child"}}]}}`, nil
	case method == "Page.getFrameTree" && session == "frame-1":
		return `{"frameTree":{"frame":{"id":"oopif"}}}`, nil
	case method == "Page.createIsolatedWorld":
		var world struct {
			FrameID   string `json:"frameId"`
			WorldName string `json:"worldName"`
		}

		if json.Unmarshal(params, &world) != nil || world.WorldName != copyWorld {
			return `!no such world`, nil
		}

		id := len(c.worlds) + 1
		c.worlds[id] = world.FrameID

		return `{"executionContextId":` + strconv.Itoa(id) + `}`, nil
	case method == "Runtime.evaluate":
		var in struct {
			ContextID int `json:"contextId"`
		}

		frame, ok := "", false
		if json.Unmarshal(params, &in) == nil {
			frame, ok = c.worlds[in.ContextID]
		}

		if !ok {
			return `!the page's own world is not read`, nil
		}

		text := c.copied[frame]
		delete(c.copied, frame)

		raw, _ := json.Marshal(text) //nolint:errchkjson // A string.

		return `{"result":{"type":"string","value":` + string(raw) + `}}`, nil
	case method == "Input.dispatchKeyEvent" && session == "page-1":
		var key struct {
			Commands []string `json:"commands"`
		}

		if json.Unmarshal(params, &key) == nil && len(key.Commands) == 1 &&
			(key.Commands[0] == "copy" || key.Commands[0] == "cut") {
			// Chrome's copy also writes its clipboard, which every tab shares.
			c.copied[c.focused] = c.selected[c.focused]
			if c.selected[c.focused] != "" {
				c.board = c.selected[c.focused]
			}
		}
	}

	return `{}`, nil
}

// select puts a selection in a frame and gives it the focus.
func (c *copyChrome) selectText(frame, text string) {
	c.state.Lock()
	defer c.state.Unlock()

	c.selected[frame], c.focused = text, frame
}

// agentCopied is an agent's own copy key in a frame, which the world keeps as it keeps any real key's.
func (c *copyChrome) agentCopied(frame, text string) {
	c.state.Lock()
	defer c.state.Unlock()

	c.copied[frame] = text
}

// write is a page's Copy button writing to the clipboard, or anything else that does.
func (c *copyChrome) write(text string) {
	c.state.Lock()
	defer c.state.Unlock()

	c.board = text
}

// keys are the keys dispatched on the tab's page session, with their parameters.
func (c *copyChrome) keys() []string {
	var out []string

	for _, line := range c.sent() {
		if rest, ok := strings.CutPrefix(line, "page-1 Input.dispatchKeyEvent "); ok {
			out = append(out, rest)
		}
	}

	return out
}

// logs is a log that tests read while the engine writes it.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// copyRig is a rig whose Chrome is a copyChrome with agent d-one's tab open, and whose log is kept.
func copyRig(t *testing.T) (rig, *copyChrome, *logs) {
	t.Helper()

	logged := &logs{}
	r := newRig(t, Config{Logger: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))})

	chrome := newCopyChrome("T-" + sessionName("d-one"))
	address, err := url.Parse(chrome.serve(t))
	require.NoError(t, err)
	r.touch(t, "devtools", address.Port())

	_, err = r.Call(t.Context(), "d-one", toolOpen, json.RawMessage(`{"url":"example.com"}`))
	require.NoError(t, err)

	// The tab and its frame were given the copy world as they started.
	require.Eventually(t, func() bool {
		return strings.Contains(strings.Join(chrome.sent(), "\n"), "frame-1 Page.addScriptToEvaluateOnNewDocument")
	}, 10*time.Second, 10*time.Millisecond)

	return r, chrome, logged
}

// quiet says that a view has nothing for its page.
func quiet(t *testing.T, v *View) {
	t.Helper()

	quietFor(t, v, 300*time.Millisecond)
}

// quietFor says that a view has nothing for its page for a while.
func quietFor(t *testing.T, v *View, wait time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()

	up, err := v.Next(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the page was given %+v", up)
}

// clickIn is the owner's click in his tab, which goes through its stream.
func clickIn(t *testing.T, v *View, st *stream) {
	t.Helper()

	do(t, v, `{"type":"mouse","action":"down","x":70,"y":120,"button":"left","clickCount":1}`)
	do(t, v, `{"type":"mouse","action":"up","x":70,"y":120,"button":"left","clickCount":1}`)

	if st != nil {
		assert.Contains(t, <-st.got, `"mousePressed"`)
		assert.Contains(t, <-st.got, `"mouseReleased"`)
	}
}

const (
	copyKey = `{"type":"key","action":"down","key":"c","code":"KeyC","keyCode":67,"modifiers":2}`
	cutKey  = `{"type":"key","action":"down","key":"x","code":"KeyX","keyCode":88,"modifiers":4}`
)

// Scenario: the owner copies a new API key out of a page (issue #1375). While
// he controls the tab, Ctrl+C there gives the text the page copied to his own
// view, and to no other: not to a second view of the same tab, not to a view
// that only watches. A copy key sent without control does nothing. Cut with
// Cmd works the same, and so does a copy in a frame of another site.
func TestTheOwnersCopyKeyGivesTheCopiedTextToHisViewOnly(t *testing.T) {
	r, chrome, _ := copyRig(t)

	st := r.stream(t, sessionName("d-one"))
	mine := r.watch(t, "d-one")
	other := r.watch(t, "d-one")
	<-st.asked
	<-st.asked

	assert.Equal(t, ControllerAgent, next(t, mine).Controller)
	assert.Equal(t, ControllerAgent, next(t, other).Controller)

	// Watching only: the key is dropped and the page told again who controls.
	chrome.selectText("main", "watched text")
	do(t, mine, copyKey)
	assert.Equal(t, ControllerAgent, next(t, mine).Controller)
	assert.Empty(t, chrome.keys(), "a key without control reaches no tab")

	do(t, mine, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, mine).Controller)
	assert.Equal(t, ControllerYou, next(t, other).Controller)

	chrome.selectText("main", "sk-test-1375")
	do(t, mine, copyKey)

	up := next(t, mine)
	assert.Equal(t, Update{Clipboard: "sk-test-1375"}, up)
	quiet(t, other)

	keys := chrome.keys()
	require.Len(t, keys, 1)
	assert.JSONEq(t, `{"type":"rawKeyDown","key":"c","code":"KeyC","windowsVirtualKeyCode":67,"modifiers":2,
		"commands":["copy"]}`, keys[0], "Ctrl+C is Chrome's copy, on the tab itself")

	// The key goes up as any other, through the tab's stream: its way down did not.
	do(t, mine, `{"type":"key","action":"up","key":"c","code":"KeyC","keyCode":67,"modifiers":2}`)
	assert.Contains(t, <-st.got, `"eventType":"keyUp"`)

	// Cmd+X in a frame of another site.
	chrome.selectText("oopif", "frame text")
	do(t, mine, cutKey)
	assert.Equal(t, Update{Clipboard: "frame text"}, next(t, mine))
	assert.Contains(t, chrome.keys()[1], `"commands":["cut"]`)
	quiet(t, other)

	// A frame of the page's own process.
	chrome.selectText("child", "child text")
	do(t, mine, copyKey)
	assert.Equal(t, Update{Clipboard: "child text"}, next(t, mine))

	// Another shortcut is the page's, through the stream, and copies nothing.
	do(t, mine, `{"type":"key","action":"down","key":"a","code":"KeyA","keyCode":65,"modifiers":2}`)
	assert.Contains(t, <-st.got, `"key":"a"`)
	quiet(t, mine)
}

// An agent's copy is never given to the owner: what its own copy key left in
// the tab is taken before the owner's key and dropped, so the owner's copy of
// nothing gives nothing, and a copy is given once. A text over the limit is
// cut to it.
func TestAnAgentsCopyAndAnOldCopyAreNeverGiven(t *testing.T) {
	r, chrome, _ := copyRig(t)

	r.stream(t, sessionName("d-one"))
	v := r.watch(t, "d-one")
	assert.Equal(t, ControllerAgent, next(t, v).Controller)

	// The agent copied in a frame; the owner's key copies nothing in the page, which has the focus.
	chrome.agentCopied("oopif", "the agent's copy")
	quiet(t, v)

	do(t, v, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, v).Controller)

	chrome.selectText("main", "")
	do(t, v, copyKey)
	quiet(t, v)

	chrome.selectText("main", "once")
	do(t, v, copyKey)
	assert.Equal(t, Update{Clipboard: "once"}, next(t, v))

	chrome.selectText("main", "")
	do(t, v, copyKey)
	quiet(t, v)

	chrome.selectText("main", strings.Repeat("a", copyTextLimit)+"é and more")
	do(t, v, copyKey)
	assert.Len(t, next(t, v).Clipboard, copyTextLimit)
}

// Scenario: the owner presses a page's own Copy button for a new API key
// (issue #1375), which writes to Chrome's clipboard with no event to catch.
// After his click in a tab he controls, what the clipboard changed to is given
// to his view alone. It is read by a page of the engine's own, at an address no
// site has, in a browser context of its own: only that origin there may read
// the clipboard, never a site the browser visits.
func TestAPagesCopyButtonGivesTheOwnerWhatItCopied(t *testing.T) {
	r, chrome, _ := copyRig(t)

	st := r.stream(t, sessionName("d-one"))
	mine := r.watch(t, "d-one")
	other := r.watch(t, "d-one")
	<-st.asked
	<-st.asked

	assert.Equal(t, ControllerAgent, next(t, mine).Controller)
	assert.Equal(t, ControllerAgent, next(t, other).Controller)

	chrome.write("what was there before")

	do(t, mine, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, mine).Controller)
	assert.Equal(t, ControllerYou, next(t, other).Controller)

	clickIn(t, mine, st)
	chrome.write("AIzaSy-made-up-key-1375")
	assert.Equal(t, Update{Clipboard: "AIzaSy-made-up-key-1375"}, next(t, mine))
	quiet(t, other)

	var grants []string

	for _, line := range chrome.sent() {
		if strings.Contains(line, "Browser.grantPermissions") {
			grants = append(grants, line)
		}
	}

	require.Len(t, grants, 1)
	assert.JSONEq(t, `{"permissions":["clipboardReadWrite"],"origin":"`+clipboardOrigin+`","browserContextId":"ctx-1"}`,
		strings.TrimPrefix(grants[0], "Browser.grantPermissions "), "only the engine's page may read the clipboard")
	assert.Contains(t, strings.Join(chrome.sent(), "\n"), "reader-1 Fetch.fulfillRequest",
		"DevTools serves the reader page; nothing reaches the network")

	// A click that copies nothing gives nothing.
	clickIn(t, mine, st)
	quietFor(t, mine, copyClickWait+300*time.Millisecond)

	// A change after the click's second is not the click's.
	chrome.write("later")
	quiet(t, mine)

	// A text over the limit is cut to it by the read a click gives from. Read
	// outside a click: 1 MiB may take longer than the click's second under
	// -race (issue #1428), and a read that ends after it is rightly dropped.
	chrome.write(strings.Repeat("a", copyTextLimit+10))

	r.mu.Lock()
	car := r.sidecar
	r.mu.Unlock()
	require.NotNil(t, car)

	read, err := car.clipboard(t.Context())
	require.NoError(t, err)
	assert.Len(t, read, copyTextLimit)

	// Handed back: the owner's click is dropped and nothing is read for it.
	do(t, mine, `{"type":"releaseControl"}`)
	assert.Equal(t, ControllerAgent, next(t, mine).Controller)
	assert.Equal(t, ControllerAgent, next(t, other).Controller)
	clickIn(t, mine, nil)
	assert.Equal(t, ControllerAgent, next(t, mine).Controller)
	chrome.write("the agent's text")
	quietFor(t, mine, copyClickWait)
}

// Review of PR #1387: a copy given through the copy key is no click's. With
// two views of one tab, a click in one and then Ctrl+C in the other within the
// second gives the text to the view whose key it was, and not to the view
// whose click is watched; nor does a click's own view get its own key's copy
// twice.
func TestACopyKeysCopyIsNoClicksChange(t *testing.T) {
	r, chrome, _ := copyRig(t)

	st := r.stream(t, sessionName("d-one"))
	clicked := r.watch(t, "d-one")
	keyed := r.watch(t, "d-one")
	<-st.asked
	<-st.asked

	assert.Equal(t, ControllerAgent, next(t, clicked).Controller)
	assert.Equal(t, ControllerAgent, next(t, keyed).Controller)

	do(t, clicked, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, clicked).Controller)
	assert.Equal(t, ControllerYou, next(t, keyed).Controller)

	clickIn(t, clicked, st)
	chrome.selectText("main", "the other view's copy")
	do(t, keyed, copyKey)
	assert.Equal(t, "the other view's copy", next(t, keyed).Clipboard)
	quietFor(t, clicked, copyClickWait+300*time.Millisecond)

	clickIn(t, clicked, st)
	chrome.selectText("main", "its own copy")
	do(t, clicked, copyKey)
	assert.Equal(t, "its own copy", next(t, clicked).Clipboard)
	quietFor(t, clicked, copyClickWait+300*time.Millisecond)
	quiet(t, keyed)
}

// Review of PR #1387: a click's second runs from its press, when the clipboard
// was read: a press held longer than that gives nothing after its release.
func TestAClicksSecondRunsFromItsPress(t *testing.T) {
	r, chrome, _ := copyRig(t)

	st := r.stream(t, sessionName("d-one"))
	v := r.watch(t, "d-one")
	<-st.asked
	assert.Equal(t, ControllerAgent, next(t, v).Controller)

	do(t, v, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, v).Controller)

	do(t, v, `{"type":"mouse","action":"down","x":70,"y":120,"button":"left","clickCount":1}`)
	time.Sleep(copyClickWait + 200*time.Millisecond)
	do(t, v, `{"type":"mouse","action":"up","x":70,"y":120,"button":"left","clickCount":1}`)
	chrome.write("written after the press's second")
	quietFor(t, v, copyClickWait+300*time.Millisecond)
}

// An agent's call that runs at any time during the owner's click, in any tab,
// makes a change of the clipboard not his: it may be the agent's copy.
func TestAClipboardChangeIsNotTheOwnersWhileAnAgentActs(t *testing.T) {
	r, chrome, _ := copyRig(t)

	st := r.stream(t, sessionName("d-one"))
	v := r.watch(t, "d-one")
	<-st.asked
	assert.Equal(t, ControllerAgent, next(t, v).Controller)

	do(t, v, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, v).Controller)

	// A call running as he presses.
	answered := r.slowCall(t, "b-cht_9", "agent_browser_press")
	clickIn(t, v, st)
	chrome.write("the agent's copy")
	quietFor(t, v, copyClickWait+300*time.Millisecond)
	answer(t, answered)
	require.NoError(t, os.Remove(filepath.Join(r.bin, "slow")))

	// A call made between his press and its release.
	do(t, v, `{"type":"mouse","action":"down","x":70,"y":120,"button":"left","clickCount":1}`)
	_, err := r.Call(t.Context(), "b-cht_9", "agent_browser_press", json.RawMessage(`{"key":"Control+c"}`))
	require.NoError(t, err)
	do(t, v, `{"type":"mouse","action":"up","x":70,"y":120,"button":"left","clickCount":1}`)
	chrome.write("another copy of the agent's")
	quietFor(t, v, copyClickWait+300*time.Millisecond)

	// With no agent acting, his click's copy is his.
	clickIn(t, v, nil)
	chrome.write("his own")
	assert.Equal(t, "his own", next(t, v).Clipboard)
}

// What the owner copies may be a secret: it is never written to the log or
// to a file of the engine's.
func TestCopiedTextIsNeverLoggedOrKept(t *testing.T) {
	r, chrome, logged := copyRig(t)

	r.stream(t, sessionName("d-one"))
	v := r.watch(t, "d-one")
	assert.Equal(t, ControllerAgent, next(t, v).Controller)

	do(t, v, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, v).Controller)

	const copiedText = "AIzaSy-made-up-key-1375"

	chrome.selectText("main", copiedText)
	do(t, v, copyKey)
	assert.Equal(t, copiedText, next(t, v).Clipboard)

	const button = "AIzaSy-made-up-button-key-1375"

	clickIn(t, v, nil)
	chrome.write(button)
	assert.Equal(t, button, next(t, v).Clipboard)

	do(t, v, `{"type":"releaseControl"}`)
	v.Close(t.Context())

	assert.Contains(t, logged.String(), "browser.taken", "the log was kept")
	assert.NotContains(t, logged.String(), copiedText)
	assert.NotContains(t, logged.String(), button)

	require.NoError(t, filepath.WalkDir(r.cfg.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		raw, err := os.ReadFile(path) //nolint:gosec // The test's own directory.
		if err != nil {
			return err
		}

		assert.NotContains(t, string(raw), copiedText, path)
		assert.NotContains(t, string(raw), button, path)

		return nil
	}))
}
