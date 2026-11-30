package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kl3inIT/hypomnema/internal/controlplane/ownerhold"
)

// The owner watching a tab (issue #219). Each agent-browser session serves
// its tab on a loopback WebSocket (cli/src/native/stream/): frames as base64
// JPEG, one on the way until it is acknowledged (`pacing=ack`), and input as
// `input_mouse` and `input_keyboard`. A View connects to it for the owner and
// puts the control gate in front of its input, which agent-browser itself
// does not have. What the page sends and is sent follows T3 Code's preview
// stream (apps/server/src/preview/ServerBrowser.ts), as OpenMausBot's does.
//
// The page may have up to frameWindow frames on their way unacknowledged:
// the View acknowledges agent-browser's frame itself while fewer are, and
// asks for at most streamFPS a second, as OpenMausBot's live view does
// (server/browser-live.ts, FRAME_WINDOW): "over a slow link one
// acknowledgement round trip per frame held a Cloud's panel to a few frames a
// second" (issue #540).

const (
	// OwnerTab is the owner's own tab, where a sign-in is made. It is made the
	// first time it is watched.
	OwnerTab = "owner"
	// maxViews is how many views may be open (OpenMausBot: four a profile).
	maxViews = 4
	// streamQuality is the frames' JPEG quality (T3 Code and OpenMausBot: 70).
	streamQuality = "70"
	// frameWindow is how many frames the page may have unacknowledged, and
	// streamFPS the most frames a second the stream sends (OpenMausBot: 2 and 15).
	frameWindow = 2
	streamFPS   = "15"
	// maxStreamMessage bounds one message of a session's stream: a frame.
	maxStreamMessage = 64 << 20
	// streamFile ends the name of the file in which a session's daemon writes its stream's port.
	streamFile = ".stream"
	// frontTimeout bounds bringing a tab to the front, as Chrome's list of its tabs is bounded (chromeTabs).
	frontTimeout = 5 * time.Second
)

// The controller a view is told: who drives its tab.
const (
	ControllerAgent = "agent"
	ControllerYou   = "you"
)

var (
	// ErrNoSuchTab reports a tab that is not open.
	ErrNoSuchTab = errors.New("no such tab")
	// ErrTooManyViews reports that as many views are open as may be.
	ErrTooManyViews = errors.New("too many browser views are open; close one first")
)

// Size is a tab's size in CSS pixels.
type Size struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Update is what a view has for the page; each part is there or empty.
type Update struct {
	// JPEG is a frame. The page acknowledges it before the next one comes.
	JPEG []byte
	// Viewport is the tab's size, to map the pointer by.
	Viewport *Size
	// URL is the tab's address.
	URL string
	// Controller is who drives the tab, ControllerAgent or ControllerYou.
	Controller string
	// Clipboard is what the owner's own copy or cut key in the tab copied, for this view only (copy.go). It may be
	// a secret: it is never logged or kept.
	Clipboard string
}

// Action is one message of the page, in T3 Code's names: `ack`,
// `takeControl`, `releaseControl`, `resize`, `mouse`, `wheel`, `key`,
// `navigate`, `history`, `reload`.
type Action struct {
	Type string `json:"type"`
	// Action is `move`, `down` or `up` for the mouse and `down` or `up` for a key.
	Action     string  `json:"action"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Button     string  `json:"button"`
	ClickCount int     `json:"clickCount"`
	// Modifiers are Chrome's bits: 1 Alt, 2 Ctrl, 4 Meta, 8 Shift.
	Modifiers int     `json:"modifiers"`
	DeltaX    float64 `json:"deltaX"`
	DeltaY    float64 `json:"deltaY"`
	Key       string  `json:"key"`
	Code      string  `json:"code"`
	Text      string  `json:"text"`
	KeyCode   int     `json:"keyCode"`
	URL       string  `json:"url"`
	// Delta is -1 for back and 1 for forward.
	Delta int `json:"delta"`
	// Width and Height are the pane's size in CSS pixels, for `resize`.
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	// Own asks, for `resize`, that the owner's own tab take the pane's own size, not its fill (fill.go): a sign-in
	// dialog's view sets it (issue #1536). An agent's tab ignores it.
	Own bool `json:"own"`
}

// streamMessage is what a session's stream sends that a view uses.
type streamMessage struct {
	Type     string `json:"type"`
	Seq      uint64 `json:"seq"`
	Data     string `json:"data"`
	URL      string `json:"url"`
	Metadata struct {
		DeviceWidth  int `json:"deviceWidth"`
		DeviceHeight int `json:"deviceHeight"`
	} `json:"metadata"`
	ViewportWidth  int `json:"viewportWidth"`
	ViewportHeight int `json:"viewportHeight"`
	Tabs           []struct {
		URL    string `json:"url"`
		Active bool   `json:"active"`
	} `json:"tabs"`
}

// View is the owner's view of one tab.
type View struct {
	e     *Engine
	s     *session
	tab   string
	order uint64
	// hold is who drives the tab (control.go).
	hold *ownerhold.Hold
	conn *websocket.Conn
	// life is the view's own context, which Close ends: a move of its tab to the front waits on it (front.go).
	life context.Context //nolint:containedctx // The view's own lifetime, which Close ends.
	stop context.CancelFunc

	messages chan streamMessage
	// again asks Next to say who controls once more: an input was dropped.
	again chan struct{}
	// copied is what the owner last copied, until Next gives it to the page; giving holds give.
	copied chan string
	give   sync.Mutex
	// click is the owner's left press, until it is let go: Do's own (clipboard.go).
	click *click

	// What follows is Next's own, and the frames also Do's.
	mu sync.Mutex
	// unacked are the frames given to the page that it has not acknowledged, oldest first.
	unacked []uint64
	// waiting is the newest frame agent-browser waits to have acknowledged, while holding is set.
	waiting  uint64
	holding  bool
	told     bool
	held     bool
	viewport Size
	url      string

	closing sync.Once
}

// Watch opens the owner's view of a tab: an agent's, by the name the agent
// has in the browser, or OwnerTab.
func (e *Engine) Watch(ctx context.Context, tab string) (*View, error) {
	hold, ok := e.holds.open(tab)
	if !ok {
		return nil, ErrTooManyViews
	}
	order, deadline := e.focus.request(tab == OwnerTab)

	v, err := e.watch(ctx, tab, hold, order, deadline)
	if err != nil {
		e.holds.unopened(hold)

		return nil, err
	}

	return v, nil
}

func (e *Engine) watch(
	ctx context.Context, tab string, hold *ownerhold.Hold, order uint64, deadline time.Time,
) (*View, error) {
	s, err := e.viewed(ctx, tab, deadline)
	if tab == OwnerTab {
		e.focus.prepared()
	}
	if err != nil {
		return nil, err
	}

	port, err := os.ReadFile(filepath.Join(e.sockets(), s.name+streamFile))
	if err != nil {
		e.unviewed(s)

		return nil, fmt.Errorf("%w: the tab has no stream: %w", ErrUnavailable, err)
	}

	// The stream outlives the request that opened it.
	streaming, stop := context.WithCancel(context.WithoutCancel(ctx))

	address := "ws://127.0.0.1:" + strings.TrimSpace(string(port)) + "/?pacing=ack&maxFps=" + streamFPS

	// No Origin is sent, which agent-browser takes from a program on this machine.
	//nolint:bodyclose // A WebSocket's response has no body left to close.
	conn, _, err := websocket.Dial(ctx, address, nil)
	if err != nil {
		stop()
		e.unviewed(s)

		return nil, fmt.Errorf("%w: reaching the tab's stream: %w", ErrUnavailable, err)
	}

	conn.SetReadLimit(maxStreamMessage)

	v := &View{
		e: e, s: s, tab: tab, order: order, hold: hold, conn: conn, life: streaming, stop: stop,
		messages: make(chan streamMessage, 8), again: make(chan struct{}, 1), copied: make(chan string, 1),
	}

	go v.pump(streaming)

	// Chrome paints only the tab in front (front.go).
	e.front(v, deadline, true)

	return v, nil
}

// viewed returns the tab's session with a view counted on it, so that it is
// not closed as idle. The owner's own tab is made when it is not there.
func (e *Engine) viewed(ctx context.Context, tab string, deadline time.Time) (*session, error) {
	if tab == OwnerTab {
		s, cdp, _, err := e.attach(ctx, OwnerTab)
		if err != nil {
			return nil, err
		}

		s.mu.Lock()
		opened := s.opened
		s.mu.Unlock()

		// A tab that is made comes in front of the others: making it is queued behind the agents' calls running,
		// as bringing a tab to the front is (front.go; review of PR #1233).
		if !opened {
			err := e.focus.alone(ctx, deadline, func() error {
				s.mu.Lock()
				defer s.mu.Unlock()

				if s.opened {
					return nil
				}

				if _, err := e.tool(ctx, s, cdp, toolOpen, json.RawMessage(`{"url":"`+blankPage+`"}`)); err != nil {
					return err
				}

				s.opened = true

				return nil
			})
			if err != nil {
				return nil, err
			}
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		e.mu.Lock()
		defer e.mu.Unlock()

		s.views++

		return s, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	s, ok := e.sessions[tab]
	if !ok || e.cdp == "" {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchTab, tab)
	}

	s.views++

	return s, nil
}

func (e *Engine) unviewed(s *session) {
	e.mu.Lock()
	defer e.mu.Unlock()

	s.views--
	s.used = e.cfg.Clock.Now()
}

// pump reads the session's stream until it ends, keeping what a view uses.
func (v *View) pump(ctx context.Context) {
	defer close(v.messages)

	for {
		_, raw, err := v.conn.Read(ctx)
		if err != nil {
			return
		}

		var m streamMessage
		if json.Unmarshal(raw, &m) != nil {
			continue
		}

		switch m.Type {
		case "frame", "status", "url", "tabs":
			select {
			case v.messages <- m:
			case <-ctx.Done():
				return
			}
		}
	}
}

// Next waits for what the page is to be given next. It fails when the tab's
// stream ended.
func (v *View) Next(ctx context.Context) (Update, error) {
	for {
		held, changed := v.hold.State()

		v.mu.Lock()
		say := !v.told || held != v.held
		v.told, v.held = true, held
		v.mu.Unlock()

		if say {
			if held {
				return Update{Controller: ControllerYou}, nil
			}

			return Update{Controller: ControllerAgent}, nil
		}

		select {
		case m, ok := <-v.messages:
			if !ok {
				return Update{}, fmt.Errorf("%w: the tab's stream ended", ErrNoSuchTab)
			}

			up, ok := v.update(m)
			if err := v.release(ctx); err != nil {
				return Update{}, fmt.Errorf("%w: the tab's stream ended: %w", ErrNoSuchTab, err)
			}

			if ok {
				return up, nil
			}
		case text := <-v.copied:
			return Update{Clipboard: text}, nil
		case <-changed:
		case <-v.again:
			v.mu.Lock()
			v.told = false
			v.mu.Unlock()
		case <-ctx.Done():
			return Update{}, ctx.Err()
		}
	}
}

// update is what a stream's message gives the page, if anything new.
func (v *View) update(m streamMessage) (Update, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()

	var up Update

	size := Size{Width: m.ViewportWidth, Height: m.ViewportHeight}
	if m.Type == "frame" {
		size = Size{Width: m.Metadata.DeviceWidth, Height: m.Metadata.DeviceHeight}
	}

	if size.Width > 0 && size.Height > 0 && size != v.viewport {
		v.viewport = size
		up.Viewport = &size
	}

	address := m.URL

	for _, tab := range m.Tabs {
		if tab.Active {
			address = tab.URL
		}
	}

	if address != "" && address != v.url {
		v.url = address
		up.URL = address
	}

	if m.Type == "frame" {
		// agent-browser waits for this frame to be acknowledged, whether or not the page is given it.
		v.waiting, v.holding = m.Seq, true

		jpeg, err := base64.StdEncoding.DecodeString(m.Data)
		if err != nil {
			return Update{}, false
		}

		v.unacked = append(v.unacked, m.Seq)
		up.JPEG = jpeg
	}

	return up, up.JPEG != nil || up.Viewport != nil || up.URL != ""
}

// release lets agent-browser send its next frame while the page has room for
// it: fewer than frameWindow frames unacknowledged.
func (v *View) release(ctx context.Context) error {
	v.mu.Lock()

	if !v.holding || len(v.unacked) >= frameWindow {
		v.mu.Unlock()

		return nil
	}

	seq := v.waiting
	v.holding = false
	v.mu.Unlock()

	return v.send(ctx, map[string]any{"type": "ack", "seq": seq})
}

// Do carries out one message of the page. Input and navigation need control:
// without it they are dropped and the page is told again who controls.
func (v *View) Do(ctx context.Context, a Action) error {
	now := v.e.cfg.Clock.Now()

	switch a.Type {
	case "ack":
		// The page acknowledges its frames in the order it was given them.
		v.mu.Lock()
		if len(v.unacked) > 0 {
			v.unacked = v.unacked[1:]
		}
		v.mu.Unlock()

		return v.release(ctx)
	case "takeControl":
		v.hold.Take(ctx, now)
		v.e.cfg.Logger.InfoContext(ctx, "the owner took a tab",
			slog.String("event", "browser.taken"), slog.String("tab", v.tab))

		return nil
	case "releaseControl":
		if v.hold.Release() {
			v.e.released(ctx, v.tab, ownerhold.ReleasedAsked)
		}

		return nil
	case "resize":
		// The tab fills the pane whoever drives (fill.go): its size is the page's
		// shape, at least a desktop wide, which an agent's work does not depend on.
		// A sign-in's view of the owner's own tab gives it the pane's own size.
		own := a.Own && v.tab == OwnerTab

		size, ok := fillPage(a.Width, a.Height)
		if own {
			size, ok = ownPage(a.Width, a.Height)
		}

		if !ok {
			return nil
		}

		v.e.ask(v, size, own)

		// A size not set leaves the tab scaled into the pane, as before: the view goes on.
		if err := v.e.resize(ctx, v.s, size); err != nil {
			v.e.cfg.Logger.WarnContext(ctx, "a tab's size could not be set",
				slog.String("event", "browser.resize_failed"), slog.String("tab", v.tab), slog.Any("err", err))
		}

		return nil
	}

	message, tool, arguments := input(a)
	if message == nil && tool == "" {
		return nil
	}

	if !v.hold.Input(now) {
		select {
		case v.again <- struct{}{}:
		default:
		}

		return nil
	}

	if command := editingCommand(a.Key, a.Modifiers); a.Type == "key" && a.Action == "down" && command != "" {
		v.e.focus.keyed()

		if v.copyKey(ctx, a, command) {
			return nil
		}
	}

	if a.Type == "mouse" && a.Button == "left" && a.Action == "down" {
		v.click = v.pressed(ctx)
	}

	if message != nil {
		err := v.send(ctx, message)

		if c := v.click; a.Type == "mouse" && a.Button == "left" && a.Action == "up" && c != nil {
			v.click = nil

			// It outlives the message that let the press go, as long as the view.
			go v.released(v.life, *c) //nolint:contextcheck // The view's own lifetime, which Close ends.
		}

		return err
	}

	return v.e.human(ctx, v.s, tool, arguments)
}

// click is the owner's left press in his tab: the clipboard as it was, a
// mark of the agents' calls and the owner's copy keys then, and the end of
// its second, which runs from the press.
type click struct {
	car      *sidecar
	before   string
	mark     uint64
	deadline time.Time
}

// pressed reads the clipboard as the owner presses, nil when no change could
// be told his: an agent's call runs, or the clipboard cannot be read.
func (v *View) pressed(ctx context.Context) *click {
	v.e.mu.Lock()
	car := v.e.sidecar
	v.e.mu.Unlock()

	if car == nil {
		return nil
	}

	// The second runs from before the read, so that no change after it is the click's (review of PR #1387).
	deadline := time.Now().Add(copyClickWait)

	mark, quiet := v.e.focus.quiet()
	if !quiet {
		return nil
	}

	before, err := car.clipboard(ctx)
	if err != nil {
		v.e.cfg.Logger.WarnContext(ctx, "the clipboard could not be read for the owner's click",
			slog.String("event", "browser.clipboard_unread"), slog.String("tab", v.tab), slog.Any("err", err))

		return nil
	}

	return &click{car: car, before: before, mark: mark, deadline: deadline}
}

// released watches the clipboard from the owner's release until a second
// after his press, and gives this view what a page's Copy button put there:
// only while he still holds the tab, and only when no agent's call ran and he
// pressed no copy key since the press, so that an agent's copy is never his
// and a key's copy goes only to the view whose key it was. A page of another tab that writes to
// the clipboard by itself in that second is not told apart (ARCHITECTURE.md).
func (v *View) released(life context.Context, c click) {
	ctx, cancel := context.WithDeadline(life, c.deadline)
	defer cancel()

	tick := time.NewTicker(copyClickPoll)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		text, err := c.car.clipboard(ctx)
		if time.Now().After(c.deadline) {
			return
		}

		if err != nil || text == c.before {
			if err != nil {
				return
			}

			continue
		}

		if held, _ := v.hold.State(); held && text != "" && v.e.focus.quietSince(c.mark) {
			v.deliver(text)
		}

		return
	}
}

// deliver has Next give the page what the owner copied. Only the newest copy waits.
func (v *View) deliver(text string) {
	v.give.Lock()
	defer v.give.Unlock()

	select {
	case <-v.copied:
	default:
	}

	v.copied <- text
}

// copyKey dispatches the owner's copy or cut key on his tab through the
// sidecar, and has Next give this view what it copied (copy.go). False when
// the key did not reach the tab that way: it then goes as any other key, and
// the page copies with nothing given.
func (v *View) copyKey(ctx context.Context, a Action, command string) bool {
	v.e.mu.Lock()
	car := v.e.sidecar
	v.e.mu.Unlock()

	if car == nil {
		return false
	}

	target, err := v.e.boundTarget(v.s)
	if err != nil {
		return false
	}

	key := map[string]any{
		"type": "rawKeyDown", "key": a.Key, "code": a.Code, "windowsVirtualKeyCode": a.KeyCode,
		"modifiers": a.Modifiers, "commands": []string{command},
	}

	text, dispatched, err := car.copyKey(ctx, target, key)
	if !dispatched {
		v.e.cfg.Logger.WarnContext(ctx, "a copy key went through the tab's stream",
			slog.String("event", "browser.copy_unread"), slog.String("tab", v.tab), slog.Any("err", err))

		return false
	}

	if text != "" {
		v.deliver(text)
	}

	return true
}

func (v *View) send(ctx context.Context, message map[string]any) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}

	return v.conn.Write(ctx, websocket.MessageText, raw)
}

// input is what the owner's action is to agent-browser: a message of its
// stream, or a tool of the session with its arguments.
func input(a Action) (message map[string]any, tool string, arguments json.RawMessage) {
	switch a.Type {
	case "mouse":
		event, ok := map[string]string{"move": "mouseMoved", "down": "mousePressed", "up": "mouseReleased"}[a.Action]
		if !ok {
			return nil, "", nil
		}

		button := a.Button
		if button == "" {
			button = "none"
		}

		return map[string]any{
			"type": "input_mouse", "eventType": event, "x": a.X, "y": a.Y, "button": button,
			"clickCount": a.ClickCount, "modifiers": a.Modifiers,
		}, "", nil
	case "wheel":
		return map[string]any{
			"type": "input_mouse", "eventType": "mouseWheel", "x": a.X, "y": a.Y,
			"deltaX": a.DeltaX, "deltaY": a.DeltaY, "modifiers": a.Modifiers,
		}, "", nil
	case "key":
		message := map[string]any{
			"type": "input_keyboard", "eventType": "keyUp", "windowsVirtualKeyCode": a.KeyCode,
			"modifiers": a.Modifiers,
		}

		if a.Key != "" {
			message["key"] = a.Key
		}

		if a.Code != "" {
			message["code"] = a.Code
		}

		switch {
		case a.Action == "up":
		case a.Action != "down":
			return nil, "", nil
		case a.Text != "":
			// A key that types: Chrome inserts the text with the key down.
			message["eventType"], message["text"] = "keyDown", a.Text
		default:
			message["eventType"] = "rawKeyDown"
		}

		return message, "", nil
	case "navigate":
		raw, err := json.Marshal(map[string]string{"url": a.URL})
		if err != nil {
			return nil, "", nil
		}

		return nil, toolOpen, raw
	case "history":
		if a.Delta < 0 {
			return nil, "agent_browser_back", nil
		}

		return nil, "agent_browser_forward", nil
	case "reload":
		return nil, "agent_browser_reload", nil
	}

	return nil, "", nil
}

// human runs a tool in a tab for the owner, who holds it.
func (e *Engine) human(ctx context.Context, s *session, tool string, arguments json.RawMessage) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	e.mu.Lock()
	cdp, cat := e.cdp, e.catalog
	e.mu.Unlock()

	if cat == nil || cdp == "" {
		return ErrUnavailable
	}

	arguments, err := cat.arguments(tool, arguments)
	if err != nil {
		// An address that is not one is the owner's slip, not the view's end.
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err = e.tool(ctx, s, cdp, tool, arguments)

	return err
}

// Close ends the view. The owner's hold outlives the last view for the grace,
// however it went (ownerhold.Closed); only releaseControl ends it at once.
func (v *View) Close(ctx context.Context) {
	v.closing.Do(func() {
		// The view opened before this one brings its tab back to the front (front.go).
		if before := v.e.focus.closed(v); before != nil {
			v.e.front(before, time.Now().Add(v.e.focus.waitFor()), false)
		}

		v.stop()
		_ = v.conn.Close(websocket.StatusNormalClosure, "")

		v.e.unviewed(v.s)
		v.e.refill(ctx, v)
		v.e.unwatched(ctx, v.s)

		v.e.holds.closed(v.hold, v.e.cfg.Clock.Now())
	})
}

func (e *Engine) released(ctx context.Context, tab, reason string) {
	e.cfg.Logger.InfoContext(ctx, "a tab went back to its agent",
		slog.String("event", "browser.released"), slog.String("tab", tab), slog.String("reason", reason))
}

// Tab is one tab of the shared browser.
type Tab struct {
	// ID is the name its agent has in the browser, or OwnerTab.
	ID    string
	URL   string
	Title string
	// Favicon is its page's icon as a data: address, once it was read (favicon.go).
	Favicon string
	// Views is how many views of it are open.
	Views int
	// Held says that the owner holds it: its agent's calls are refused.
	Held bool
}

// Tabs lists the open tabs, and says whether the owner holds any of them.
// It starts nothing.
func (e *Engine) Tabs(ctx context.Context) ([]Tab, bool) {
	held := e.holds.held()

	e.mu.Lock()

	if e.cdp == "" {
		e.mu.Unlock()

		return nil, len(held) > 0
	}

	cdp := e.cdp
	tabs := make([]Tab, 0, len(e.sessions))
	targets := map[string]int{}

	for agent, s := range e.sessions {
		tab := Tab{ID: agent, Views: s.views, Held: held[agent]}

		// agent-browser keeps the tab a session is pinned to, and its last address, in a file.
		var bound struct {
			TargetID string `json:"targetId"`
			URL      string `json:"url"`
		}

		if raw, err := os.ReadFile(filepath.Join(e.sockets(), s.name+boundTab)); err == nil &&
			json.Unmarshal(raw, &bound) == nil {
			tab.URL = bound.URL
			targets[bound.TargetID] = len(tabs)
		}

		tabs = append(tabs, tab)
	}

	e.mu.Unlock()

	// The titles, and the addresses as they are now, are Chrome's own list of its tabs. agent-browser's
	// `tab list` keeps the title a tab had when its daemon first saw it (tried on zm, 2026-11-12).
	for _, target := range chromeTabs(ctx, cdp) {
		if i, ok := targets[target.ID]; ok {
			tabs[i].URL, tabs[i].Title = target.URL, target.Title
			tabs[i].Favicon = e.iconOf(ctx, cdp, target.ID, target.URL)
		}
	}

	return tabs, len(held) > 0
}

// chromeTab is one of Chrome's targets as its DevTools port lists them.
type chromeTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// chromeTabs asks Chrome's DevTools port, on loopback, for its tabs; none
// when it does not answer.
func chromeTabs(ctx context.Context, cdp string) []chromeTab {
	address, err := url.Parse(cdp)
	if err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address.Host+"/json/list", nil)
	if err != nil {
		return nil
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close() //nolint:errcheck // The answer was read or the read failed.

	var listed []chromeTab
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&listed) != nil {
		return nil
	}

	return listed
}

// streamPorts are the ports the sessions' streams listen on.
func (e *Engine) streamPorts() []uint16 {
	files, _ := filepath.Glob(filepath.Join(e.sockets(), "*"+streamFile))

	ports := make([]uint16, 0, len(files))

	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // agent-browser's own file, under the engine's directory.
		if err != nil {
			continue
		}

		if port, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 16); err == nil {
			ports = append(ports, uint16(port))
		}
	}

	return ports
}
