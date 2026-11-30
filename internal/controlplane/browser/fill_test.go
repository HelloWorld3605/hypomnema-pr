package browser

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A pane's page is its shape at least a desktop wide and at most twice as
// tall as wide, as OpenMausBot's fillPage; a pane out of bounds gives none.
func TestFillPage(t *testing.T) {
	for _, c := range []struct {
		name          string
		width, height float64
		page          Size
		ok            bool
	}{
		{name: "a wide pane is its own size", width: 1600.4, height: 900, page: Size{1600, 900}, ok: true},
		{name: "a narrow pane keeps a desktop's width", width: 640, height: 480, page: Size{1280, 960}, ok: true},
		{name: "a tall pane is cut at twice its width", width: 390, height: 844, page: Size{1280, 2560}, ok: true},
		{name: "a collapsed pane", width: 0, height: 0},
		{name: "a pane too large", width: 5000, height: 900},
		{name: "not a number", width: math.NaN(), height: 900},
	} {
		t.Run(c.name, func(t *testing.T) {
			page, ok := fillPage(c.width, c.height)
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.page, page)
		})
	}
}

// A sign-in's page is the pane's own size, as T3 Code's, within the same bounds (issue #1536).
func TestOwnPage(t *testing.T) {
	for _, c := range []struct {
		name          string
		width, height float64
		page          Size
		ok            bool
	}{
		{name: "a desktop's dialog", width: 1408.4, height: 702, page: Size{1408, 702}, ok: true},
		{name: "a phone's dialog keeps its narrow width", width: 390, height: 640, page: Size{390, 640}, ok: true},
		{name: "a collapsed pane", width: 0, height: 0},
		{name: "a pane too large", width: 5000, height: 900},
		{name: "not a number", width: 390, height: math.NaN()},
	} {
		t.Run(c.name, func(t *testing.T) {
			page, ok := ownPage(c.width, c.height)
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.page, page)
		})
	}
}
