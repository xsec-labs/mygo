//go:build darwin

package darwin

import (
	"bytes"
	"image"
	"image/png"
	"strings"

	"github.com/egoist/mygo/internal/platform"
)

func (b *Backend) EnableMenuMarks() { b.markItem = markItem }

// blankIcon keeps the room of an icon on an item without one.
var blankIcon = &platform.MenuIcon{PNG: blankPNG(), Template: true}

func blankPNG() []byte {
	var buf bytes.Buffer
	png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1))) // of an image in memory into memory
	return buf.Bytes()
}

// markItem gives item, that of it in the menu of m, its letter,
// which AppKit takes as a key equivalent without modifiers while the menu is
// open.
func markItem(b *Backend, menu, item id, m *platform.Menu, it *platform.MenuItem, owner int) {
	// The icons are buildItem's; menuImage is linked once an item has one.
	if it.Icon == nil && m.HasIcons() && !it.Heading() && menuImage != nil {
		send(item, "setImage:", uintptr(menuImage(blankIcon)))
	}
	// An item with a submenu takes no key; of items sharing a letter, the
	// first enabled one takes it.
	if it.Letter == 0 || it.Submenu != nil {
		return
	}
	if winner := m.ItemForLetter(it.Letter); winner != nil && winner != it {
		return
	}
	key := nsString(strings.ToLower(string(it.Letter)))
	if it.Accelerator == "" {
		send(item, "setKeyEquivalent:", uintptr(key))
		send(item, "setKeyEquivalentModifierMask:", 0)
		return
	}
	// The shortcut shows; a hidden twin of the item takes the letter.
	twin := b.buildItem(&platform.MenuItem{ID: it.ID, Label: it.Label, Role: it.Role, Enabled: it.Enabled}, owner, menuMetrics{})
	send(twin, "setKeyEquivalent:", uintptr(key))
	send(twin, "setKeyEquivalentModifierMask:", 0)
	send(twin, "setHidden:", 1)
	if respondsTo(twin, "setAllowsKeyEquivalentWhenHidden:") {
		send(twin, "setAllowsKeyEquivalentWhenHidden:", 1)
	}
	send(menu, "addItem:", uintptr(twin))
}
