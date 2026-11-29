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
}

func newCopyChrome(target string) *copyChrome {
	c := &copyChrome{
		fakeChrome: &fakeChrome{}, target: target,
		selected: map[string]string{}, copied: map[string]string{}, focused: "main", worlds: map[int]string{},
	}
	c.withParams = c.answer

	return c
}

func (c *copyChrome) answer(method, session string, params json.RawMessage) (string, []string) {
	c.state.Lock()
	defer c.state.Unlock()

	switch {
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
			c.copied[c.focused] = c.selected[c.focused]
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

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	up, err := v.Next(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the page was given %+v", up)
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

// What the owner copies may be a secret: it is never written to the log or
// to a file of the engine's.
func TestCopiedTextIsNeverLoggedOrKept(t *testing.T) {
	r, chrome, logged := copyRig(t)

	r.stream(t, sessionName("d-one"))
	v := r.watch(t, "d-one")
	assert.Equal(t, ControllerAgent, next(t, v).Controller)

	do(t, v, `{"type":"takeControl"}`)
	assert.Equal(t, ControllerYou, next(t, v).Controller)

	const secret = "AIzaSy-made-up-key-1375"

	chrome.selectText("main", secret)
	do(t, v, copyKey)
	assert.Equal(t, secret, next(t, v).Clipboard)

	do(t, v, `{"type":"releaseControl"}`)
	v.Close(t.Context())

	assert.Contains(t, logged.String(), "browser.taken", "the log was kept")
	assert.NotContains(t, logged.String(), secret)

	require.NoError(t, filepath.WalkDir(r.cfg.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		raw, err := os.ReadFile(path) //nolint:gosec // The test's own directory.
		if err != nil {
			return err
		}

		assert.NotContains(t, string(raw), secret, path)

		return nil
	}))
}
