//go:build darwin

package e2e

import (
	"slices"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/internal/darwin"
	"github.com/egoist/mygo/internal/platform"
)

// AppKit takes the letter of a menu item as its key equivalent without
// modifiers, the hidden twin's of an item with a shortcut too.
func TestMenuLettersAreKeyEquivalents(t *testing.T) {
	icon := &platform.MenuIcon{W: 32, H: 32, Mask: slices.Repeat([]byte{255}, 32*32), Size: 16}
	item := func(id int, label string, letter rune) *platform.MenuItem {
		return &platform.MenuItem{ID: id, Label: label, Letter: letter, Enabled: true, Visible: true}
	}
	rename, off, open, share := item(1, "Rename", 'R'), item(2, "Off", 'O'), item(3, "Open", 'O'), item(4, "Share", 'S')
	rename.Icon = icon
	off.Enabled = false
	share.Accelerator = "CmdOrCtrl+Shift+S"
	m := &platform.Menu{Items: []*platform.MenuItem{rename, off, open, share}}
	for letter, want := range map[string]int{"r": 1, "o": 3, "s": 4, "x": 0} {
		var chosen int
		var images []bool
		mygo.RunOnMain(func() { chosen, images = darwin.TestMenuLetter(m, letter) })
		if chosen != want {
			t.Errorf("%q chose item %d, want %d", letter, chosen, want)
		}
		// Every item of a menu with icons leaves their room.
		if !slices.Equal(images, []bool{true, true, true, true}) {
			t.Errorf("items with images: %v", images)
		}
	}
}
