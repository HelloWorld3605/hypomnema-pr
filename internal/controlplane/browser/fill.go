package browser

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"time"
)

// A tab fills the pane the owner watches it in (issue #193), as T3 Code's and
// OpenMausBot's views do: the page sends the pane's size as it changes, and
// the tab takes the pane's shape. As OpenMausBot's fill
// (server/browser/viewers/viewport.ts, fillPage), the tab is never narrower
// than a desktop, so a site keeps the layout the agents working in it know
// while the owner watches from a phone or a narrow pane; the view scales it
// down to the pane. T3 Code gives the tab the pane's own size, which suits a
// browser only a person uses: the owner's own tab takes it while a sign-in
// dialog shows it (issue #1536), so the site shows at its real size and a
// phone gets its narrow layout; the tab fills the panes left once the dialog
// closes.

// standardPage is the size agent-browser gives a tab (cli/src/native/actions.rs,
// handle_viewport), which a tab goes back to when nobody watches it.
var standardPage = Size{Width: 1280, Height: 720}

// Bounds of a pane and of the page it gives, OpenMausBot's VIEWPORT_LIMITS
// and T3 Code's resize: a pane outside them (a collapsed one, say) leaves the
// tab as it is.
const (
	minPane = 100
	maxPage = 3840
	// maxFillRatio is how many times as tall as wide a filled page is at
	// most; a taller pane shows bands above and below it (OpenMausBot).
	maxFillRatio = 2
	// viewportTimeout bounds setting a tab's size.
	viewportTimeout = 30 * time.Second
)

// toolViewport is agent-browser's tool that sets a tab's size. It is in its
// `mobile` set, not the `core` one agents are offered: only the owner's view
// and a take (film.go) set a size.
const toolViewport = "agent_browser_set_viewport"

// fillPage is the page that fills a pane of the given CSS size: the pane's
// shape at least a desktop wide, at most twice as tall as wide. ok is false
// for a pane out of bounds.
func fillPage(width, height float64) (Size, bool) {
	if math.IsNaN(width) || math.IsNaN(height) || width < minPane || height < minPane ||
		width > maxPage || height > maxPage {
		return Size{}, false
	}

	w := max(int(math.Round(width)), standardPage.Width)
	h := min(int(math.Round(height*float64(w)/width)), maxFillRatio*w, maxPage)

	return Size{Width: w, Height: h}, true
}

// ownPage is the page that is a pane's own CSS size, as T3 Code's tab is
// (issue #1536), within fillPage's bounds. ok is false for a pane out of
// bounds.
func ownPage(width, height float64) (Size, bool) {
	if math.IsNaN(width) || math.IsNaN(height) || width < minPane || height < minPane ||
		width > maxPage || height > maxPage {
		return Size{}, false
	}

	return Size{Width: int(math.Round(width)), Height: int(math.Round(height))}, true
}

// resize gives a session's tab a size, unless it has it already.
func (e *Engine) resize(ctx context.Context, s *session, size Size) error {
	e.mu.Lock()
	cdp := e.cdp
	e.mu.Unlock()

	if cdp == "" {
		return ErrUnavailable
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// A tab filmed for a take keeps the take's size until it stops (film.go), which gives it back its own.
	if s.released || s.filming || s.size == size || (s.size == Size{} && size == standardPage) {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, viewportTimeout)
	defer cancel()

	if err := e.setViewport(ctx, s, cdp, size); err != nil {
		return err
	}

	s.size = size

	return nil
}

// asked is the size one view gives its tab: own when it is the pane's own
// size (ownPage), else the pane's fill (fillPage).
type asked struct {
	view *View
	size Size
	own  bool
}

// ask keeps the size a view gives its tab, the newest last, so that the views
// left can give the tab theirs back (refill).
func (e *Engine) ask(v *View, size Size, own bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	v.s.asked = slices.DeleteFunc(v.s.asked, func(a asked) bool { return a.view == v })
	v.s.asked = append(v.s.asked, asked{view: v, size: size, own: own})
}

// refill forgets a view that closed, and when it gave the tab its own size,
// gives the tab the fill of the newest view left that fills it: the Browser
// pane is filled again once a sign-in dialog closes (issue #1536).
func (e *Engine) refill(ctx context.Context, v *View) {
	e.mu.Lock()

	var (
		own  bool
		fill Size
	)

	v.s.asked = slices.DeleteFunc(v.s.asked, func(a asked) bool {
		if a.view == v {
			own = a.own

			return true
		}

		return false
	})

	for _, a := range v.s.asked {
		if !a.own {
			fill = a.size
		}
	}

	e.mu.Unlock()

	if !own || fill == (Size{}) {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), viewportTimeout)
	defer cancel()

	if err := e.resize(ctx, v.s, fill); err != nil {
		e.cfg.Logger.WarnContext(ctx, "a tab's size could not be set back",
			slog.String("event", "browser.resize_failed"), slog.String("session", v.s.name), slog.Any("err", err))
	}
}

// unwatched gives a tab nobody watches any more its standard size back, as
// OpenMausBot's fill does with no viewer: an agent's screenshots and clicks
// go back to the page it knows.
func (e *Engine) unwatched(ctx context.Context, s *session) {
	e.mu.Lock()
	watched := s.views > 0
	e.mu.Unlock()

	if watched {
		return
	}

	// The view has ended, maybe with its context: setting the size back outlives it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), viewportTimeout)
	defer cancel()

	if err := e.resize(ctx, s, standardPage); err != nil {
		e.cfg.Logger.WarnContext(ctx, "a tab's size could not be set back",
			slog.String("event", "browser.resize_failed"), slog.String("session", s.name), slog.Any("err", err))
	}
}
