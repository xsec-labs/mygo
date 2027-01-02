//go:build darwin

package e2e

import (
	"bytes"
	"image"
	"image/png"
	"slices"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/internal/darwin"
	"github.com/egoist/mygo/internal/platform"
)

// AppKit takes the letter of a menu item as its key equivalent without
// modifiers, the hidden twin's of an item with a shortcut too.
func TestMenuLettersAreKeyEquivalents(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	icon, err := mygo.NewMenuIcon(buf.Bytes(), true)
	if err != nil {
		t.Fatal(err)
	}
	item := func(id int, label string, letter rune) *platform.MenuItem {
		return &platform.MenuItem{ID: id, Label: label, Letter: letter, Enabled: true, Visible: true}
	}
	rename, off, open, share := item(1, "Rename", 'R'), item(2, "Off", 'O'), item(3, "Open", 'O'), item(4, "Share", 'S')
	rename.Icon = icon.PlatformMenuIcon()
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
