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

// markItem gives item, that of it in the menu of m, its icon and its letter,
// which AppKit takes as a key equivalent without modifiers while the menu is
// open.
func markItem(b *Backend, menu, item id, m *platform.Menu, it *platform.MenuItem, owner int) {
	icon := it.Icon
	if icon == nil && m.HasIcons() && !it.Heading() {
		// The room of an icon.
		icon = &platform.MenuIcon{W: 1, H: 1, Mask: []byte{0}, Size: 16}
	}
	if icon != nil {
		send(item, "setImage:", uintptr(menuImage(icon)))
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
	twin := b.buildItem(&platform.MenuItem{ID: it.ID, Label: it.Label, Role: it.Role, Enabled: it.Enabled}, owner)
	send(twin, "setKeyEquivalent:", uintptr(key))
	send(twin, "setKeyEquivalentModifierMask:", 0)
	send(twin, "setHidden:", 1)
	if respondsTo(twin, "setAllowsKeyEquivalentWhenHidden:") {
		send(twin, "setAllowsKeyEquivalentWhenHidden:", 1)
	}
	send(menu, "addItem:", uintptr(twin))
}

// menuImage returns an autoreleased template image of icon, which AppKit
// draws in the color of the item's text.
func menuImage(icon *platform.MenuIcon) id {
	img := image.NewNRGBA(image.Rect(0, 0, icon.W, icon.H))
	for i, a := range icon.Mask {
		img.Pix[i*4+3] = a
	}
	var buf bytes.Buffer
	png.Encode(&buf, img) // of an image in memory into memory
	ns := autorelease(send(send(class("NSImage"), "alloc"), "initWithData:", uintptr(nsData(buf.Bytes()))))
	msgSetSize(ns, sel("setSize:"), NSSize{float64(icon.Size), float64(icon.Size)})
	send(ns, "setTemplate:", 1)
	return ns
}
