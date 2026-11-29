package browser

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The owner copying text out of a tab (issue #1375). While he controls a tab,
// his Ctrl or Cmd + C or X there gives the text the page just copied to his
// own view, and to no other.
//
// Chrome keeps one clipboard for every tab, the agents' included, so it is
// not read back: what a real copy or cut key copies is kept by a script in a
// world of the engine's own, which the page's scripts and agent-browser's
// cannot see, and is taken once, right before and right after the owner's key.
// What an agent's key left is taken before and dropped. The key itself is
// dispatched on the sidecar's session of the tab (sidecar.go), with Chrome's
// editing command, and its answer waited for, so that the copy is there when
// it is read; the rest of his keys go through agent-browser's stream (view.go).
//
// The script, the limit and the take are OpenMausBot's
// (server/browser/cdp/targets.ts:13-48, BOOTSTRAP, CLIPBOARD_TEXT_LIMIT,
// __ombTakeCopy; server/browser/cdp/page.ts:437-442, takeCopiedText;
// server/browser/viewers/core.ts:940-953), Apache License 2.0, Copyright 2026
// Milind Soni and OpenMausBot contributors (third_party/openmausbot/), which
// adapted the script from T3 Code's CLIPBOARD_SCRIPT
// (apps/server/src/preview/ServerBrowser.ts), MIT License, Copyright 2026 T3
// Tools Inc. (third_party/t3code/). The editing command and the read of each
// frame's world without the runtime enabled are T3 Code's (editingCommand,
// takeSessionCopies). Changed: written in Go, on the sidecar's connection
// beside agent-browser's, and the text is cut to the limit here as well as in
// the page.
//
// The text may be a secret: it is never logged, kept or given to an agent.

const (
	// copyWorld is the world the script runs in, in every frame.
	copyWorld = "hypomnema-copy"
	// copyTextLimit is the most of a copy the owner is given, in bytes (OpenMausBot's CLIPBOARD_TEXT_LIMIT).
	copyTextLimit = 1 << 20
	// copyWait bounds the owner's copy key and the reads around it.
	copyWait = 5 * time.Second
)

// copyScript runs in the copy world of every document before the page's own
// scripts (OpenMausBot's BOOTSTRAP, renamed).
var copyScript = `(() => {
  if (globalThis.__hypomnemaCopies) return;
  globalThis.__hypomnemaCopies = true;
  let keying = false;
  let copied = "";
  addEventListener("keydown", (event) => {
    if (!event.isTrusted || event.altKey || event.ctrlKey === event.metaKey) return;
    const key = event.key.toLowerCase();
    if (key !== "c" && key !== "x") return;
    keying = true;
    copied = "";
    setTimeout(() => { keying = false; });
  }, true);
  const selection = () => {
    let field = document.activeElement;
    while (field && field.shadowRoot && field.shadowRoot.activeElement) field = field.shadowRoot.activeElement;
    if ((field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement) && field.selectionStart !== null)
      return field.value.slice(field.selectionStart, field.selectionEnd ?? field.selectionStart);
    return String(document.getSelection() ?? "");
  };
  const record = (text) => { copied = String(text ?? "").slice(0, ` + strconv.Itoa(copyTextLimit) + `); };
  const snapshot = (event) => { if (keying && event.isTrusted) record(selection()); };
  const replace = (event) => {
    if (keying && event.isTrusted && event.defaultPrevented)
      record(event.clipboardData && event.clipboardData.getData("text/plain"));
  };
  for (const type of ["copy", "cut"]) {
    addEventListener(type, snapshot, true);
    addEventListener(type, replace);
  }
  globalThis.__hypomnemaTakeCopy = () => { const text = copied; copied = ""; return text; };
})();`

// takeCopyExpression takes a frame's copy from its copy world.
const takeCopyExpression = "typeof __hypomnemaTakeCopy === 'function' ? __hypomnemaTakeCopy() : ''"

// errNoTab reports a tab the sidecar is not attached to.
var errNoTab = errors.New("the sidecar has no session of the tab")

// editingCommand is Chrome's editing command for a copy or cut key: C or X
// with Ctrl or Cmd alone, Shift aside; "" for any other key (T3 Code's
// editingCommand). Chrome on Linux copies on Ctrl+C by itself and not on Cmd+C;
// with the command it copies on both.
func editingCommand(key string, modifiers int) string {
	if held := modifiers & 0b0111; held != 2 && held != 4 {
		return ""
	}

	switch strings.ToLower(key) {
	case "c":
		return "copy"
	case "x":
		return "cut"
	}

	return ""
}

// recordCopies has a page or a frame keep what its copy keys copy, in every
// document it will load and in the one it has. Chrome runs a script for new
// documents only while the session's Page domain is on (T3 Code's recordCopies).
func recordCopies(ctx context.Context, c *cdpConn, session string) {
	if c.send(ctx, "Page.enable", map[string]any{}, session, nil) != nil {
		return
	}

	_ = c.send(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": copyScript, "worldName": copyWorld, "runImmediately": true,
	}, session, nil)
}

// copyKey dispatches the owner's copy or cut key on a tab and returns what it
// copied, "" when nothing. dispatched says the key reached the tab.
func (s *sidecar) copyKey(
	ctx context.Context, target string, key map[string]any,
) (text string, dispatched bool, err error) {
	session, ok := s.targets.page(target)
	if !ok {
		return "", false, errNoTab
	}

	ctx, cancel := context.WithTimeout(ctx, copyWait)
	defer cancel()

	// What an earlier key copied, an agent's included, is not the owner's.
	s.takeCopy(ctx, session)

	if err := s.conn.send(ctx, "Input.dispatchKeyEvent", key, session, nil); err != nil {
		return "", false, err
	}

	return s.takeCopy(ctx, session), true, nil
}

// takeCopy takes what a copy key copied in a tab: from each frame of its page
// session and of the sessions of its frames of other sites, the first copy
// found. Each frame's is taken, so none is given again.
func (s *sidecar) takeCopy(ctx context.Context, page string) string {
	found := ""

	for _, session := range s.targets.tree(page) {
		for _, frame := range s.frames(ctx, session) {
			if text := s.frameCopy(ctx, session, frame); found == "" {
				found = text
			}
		}
	}

	return cut(found, copyTextLimit)
}

// frames are the frames a session's process holds, its own first.
func (s *sidecar) frames(ctx context.Context, session string) []string {
	type node struct {
		Frame struct {
			ID string `json:"id"`
		} `json:"frame"`
		ChildFrames []json.RawMessage `json:"childFrames"`
	}

	var tree struct {
		FrameTree json.RawMessage `json:"frameTree"`
	}

	if s.conn.send(ctx, "Page.getFrameTree", map[string]any{}, session, &tree) != nil {
		return nil
	}

	var ids []string

	var walk func(raw json.RawMessage)

	walk = func(raw json.RawMessage) {
		var n node
		if json.Unmarshal(raw, &n) != nil || n.Frame.ID == "" {
			return
		}

		ids = append(ids, n.Frame.ID)

		for _, child := range n.ChildFrames {
			walk(child)
		}
	}

	walk(tree.FrameTree)

	return ids
}

// frameCopy takes a frame's copy from its copy world. The world is the one
// the script runs in: Chrome keeps a session's worlds by their name.
func (s *sidecar) frameCopy(ctx context.Context, session, frame string) string {
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}

	if s.conn.send(ctx, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": copyWorld},
		session, &world) != nil || world.ExecutionContextID == 0 {
		return ""
	}

	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}

	if s.conn.send(ctx, "Runtime.evaluate", map[string]any{
		"expression": takeCopyExpression, "contextId": world.ExecutionContextID, "returnByValue": true,
	}, session, &out) != nil {
		return ""
	}

	text, _ := out.Result.Value.(string)

	return text
}

// cut is at most limit bytes of text, ending on a whole character.
func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}

	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}

	return text[:limit]
}
