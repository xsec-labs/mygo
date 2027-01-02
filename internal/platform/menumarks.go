package platform

// MenuIcon is the icon of a menu item: the coverage of its pixels, W×H of
// them, a byte each, which the menu draws Size DIPs square in the color of
// its text.
type MenuIcon struct {
	W, H int
	Mask []byte
	Size int
}

// MenuMarker is a Backend whose menus draw the icons of items and take
// their letters, once asked to. A backend makes the code reachable there
// only, so that apps giving no item either don't link it.
type MenuMarker interface{ EnableMenuMarks() }

// Marker is the backend, which sets it as it is made.
var Marker MenuMarker

// EnableMenuMarks has the menus shown from now on draw the items' icons and
// take their letters.
func EnableMenuMarks() {
	if Marker != nil {
		Marker.EnableMenuMarks()
	}
}

// MenuLetter returns r as the letter of an item, an ASCII capital, or 0
// when it is not an ASCII letter.
func MenuLetter(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		return r
	case r >= 'a' && r <= 'z':
		return r - 'a' + 'A'
	}
	return 0
}

// ItemForLetter returns the item of m that the letter r, in either case,
// chooses: the first one visible and enabled with it, or nil.
func (m *Menu) ItemForLetter(r rune) *MenuItem {
	if r = MenuLetter(r); r == 0 {
		return nil
	}
	for _, it := range m.Items {
		if it.Letter == r && it.Visible && it.Enabled && it.Type != MenuItemSeparator {
			return it
		}
	}
	return nil
}

// HasIcons reports whether a visible item of m has an icon: the others then
// leave its room, so that their labels stay aligned.
func (m *Menu) HasIcons() bool {
	for _, it := range m.Items {
		if it.Visible && it.Icon != nil {
			return true
		}
	}
	return false
}

// Heading reports a disabled item of a label alone, which names the items
// below it and so does not leave an icon's room in its menu.
func (it *MenuItem) Heading() bool {
	return !it.Enabled && it.Icon == nil && it.Letter == 0 && it.Submenu == nil && it.Accelerator == ""
}
