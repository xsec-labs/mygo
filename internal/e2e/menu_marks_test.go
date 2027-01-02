//go:build !js

package e2e

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/uiv0"
)

// A context menu whose items have icons and letters shows them, and a key
// pressed while it is open chooses the item of the letter, in the innermost
// menu open.
func TestContextMenuIconsAndLetters(t *testing.T) {
	svg, err := ui.ParseSVG([]byte(`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="8"/></svg>`))
	if err != nil {
		t.Fatal(err)
	}
	icon, err := mygo.NewMenuIconSVG(svg, true)
	if err != nil {
		t.Fatal(err)
	}
	var frames atomic.Int32
	var chosen atomic.Value
	chosen.Store("")
	view := func(c *ui.Context) {
		frames.Add(1)
		ui.Box(c).Fill().Children(func() {
			ui.Box(c).Size(200, 100).Background(ui.RGB(255, 0, 0)).ContextMenu(func(m *ui.Menu) {
				pick := func(it *ui.MenuItem, name string) {
					if it.Chosen() {
						chosen.Store(name)
					}
				}
				pick(m.Item("Rename").Icon(icon).Letter('r'), "rename")
				pick(m.Item("Off").Icon(icon).Letter('O').Disabled(true), "off")
				pick(m.Item("Open").Letter('O'), "open")
				m.Separator()
				pick(m.Submenu("More", func(m *ui.Menu) {
					pick(m.Item("Inner").Letter('N'), "inner")
				}).Icon(icon).Letter('M'), "more")
			})
		})
	}
	w := newWindow(t, mygo.WindowOptions{Title: "Menu letters", Width: 400, Height: 300, Content: ui.View(view)})
	eventually(t, "a frame", func() bool { return frames.Load() > 0 })
	if _, ok := popupMenus(); !ok {
		t.Skip("context menu automation not available on this platform")
	}
	open := func() {
		t.Helper()
		if !rightClick(w, 100, 50) {
			t.Skip("context menu automation not available on this platform")
		}
		var menus [][]string
		eventually(t, "the context menu", func() bool {
			menus, _ = popupMenus()
			return len(menus) == 1
		})
		if want := []string{"Rename", "Off", "Open", "-", "More"}; !slices.Equal(menus[0], want) {
			t.Errorf("the menu shows %q, want %q", menus[0], want)
		}
	}
	closed := func(want string) {
		t.Helper()
		eventually(t, "the choice of "+want, func() bool { return chosen.Load() == want })
		eventually(t, "the menu to close", func() bool {
			menus, _ := popupMenus()
			return len(menus) == 0
		})
		chosen.Store("")
	}

	open()
	if !pressMenuKey("r") {
		t.Skip("key presses in menus not available on this platform")
	}
	closed("rename")

	// The disabled item takes no letter: the next one with it does.
	open()
	pressMenuKey("o")
	closed("open")

	// The letter of a submenu's item opens it, whose letters then apply.
	if !lettersOpenSubmenus {
		return
	}
	open()
	pressMenuKey("m")
	eventually(t, "the submenu", submenuShown)
	// The letters of the menu below do nothing meanwhile, also with nothing
	// selected in the submenu: had this one chosen Rename, the next could
	// not choose Inner.
	deselectSubmenu()
	pressMenuKey("r")
	pressMenuKey("n")
	closed("inner")
}
