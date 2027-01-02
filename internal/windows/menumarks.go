//go:build windows && (amd64 || arm64)

package windows

import (
	"slices"
	"syscall"
	"unsafe"

	"github.com/egoist/mygo/internal/platform"
)

// The icons of popup menus' items show in a column after that of checks, in
// the items MyGo draws (menudraw.go), and as the items' bitmaps where
// Windows draws them. A letter shows where a shortcut would, and a hook of
// the menu's loop takes its key: Windows' own mnemonics would take an item's
// first letter for one too, and only choose an & in its label. The letter of
// an item ends the menus and chooses it, and that of a submenu drives the
// menu to it with the keys a keyboard presses, which open it.

const (
	miimBitmap        = 0x0080
	whMsgFilter       = ^uintptr(0) // -1
	msgfMenu          = 2
	noMirrorBitmap    = 0x80000000
	wmUninitMenuPopup = 0x0125
	vkReturn, vkUp    = 0x0D, 0x26
	vkDown            = 0x28
	menuIconLogicalPx = 16
)

var (
	procImmAssociateContext = imm32.NewProc("ImmAssociateContext")
	procGetFocus            = user32.NewProc("GetFocus")
)

// menuMarks shows the icons of popup menus' items and takes their letters.
type menuMarks interface {
	// menu marks the popup menu h of m, whose items by position are
	// items, and their looks where MyGo draws them, else nil.
	menu(h uintptr, m *platform.Menu, items []*platform.MenuItem, looks []*menuLook, owner int)
	// track takes the keys of the menus shown until done, which returns
	// the command a letter chose, or 0.
	track(owner uintptr) (done func() uint16)
	// opened and closed follow the menus shown.
	opened(h uintptr)
	closed(h uintptr)
	// drop forgets the menus of owner.
	drop(owner int)
}

func (b *Backend) EnableMenuMarks() {
	if b.marks == nil {
		k := &winMarks{b: b, menus: map[uintptr]*markedMenu{}}
		k.callback = syscall.NewCallback(k.filter)
		b.marks = k
	}
}

type markedMenu struct {
	m       *platform.Menu
	items   []*platform.MenuItem // by position
	owner   int
	bitmaps []uintptr
}

type winMarks struct {
	b     *Backend
	menus map[uintptr]*markedMenu // by HMENU
	shown []uintptr               // the innermost last
	// chosen is the command of the item a letter chose.
	chosen uint16
	// callback is filter's, made once: callbacks are never freed.
	callback, hook uintptr
}

func (k *winMarks) menu(h uintptr, m *platform.Menu, items []*platform.MenuItem, looks []*menuLook, owner int) {
	mm := &markedMenu{m: m, items: items, owner: owner}
	k.menus[h] = mm
	icons := m.HasIcons()
	for pos, it := range items {
		if it.Type == platform.MenuItemSeparator {
			continue
		}
		letter := ""
		if it.Letter != 0 && it.Accelerator == "" {
			letter = string(it.Letter)
		}
		if looks != nil {
			l := looks[pos]
			l.iconColumn, l.icon, l.drawIcon = icons && !it.Heading(), it.Icon, drawMenuIcon
			if letter != "" {
				l.accel = letter
			}
			continue
		}
		mi := menuItemInfo{}
		mi.Size = uint32(unsafe.Sizeof(mi))
		if letter != "" {
			mi.Mask |= miimString
			mi.TypeData = u16(it.Label + "\t" + letter)
		}
		// Windows leaves the room of a bitmap on the items without one.
		if it.Icon != nil {
			if bmp := k.bitmap(it.Icon, it.Enabled); bmp != 0 {
				mm.bitmaps = append(mm.bitmaps, bmp)
				mi.Mask |= miimBitmap
				mi.BmpItem = bmp
			}
		}
		if mi.Mask != 0 {
			procSetMenuItemInfoW.Call(h, uintptr(pos), 1, uintptr(unsafe.Pointer(&mi)))
		}
	}
}

// bitmap returns icon in the color of the menu's text, for an item Windows
// draws: 32 bits a pixel, premultiplied by their coverage.
func (k *winMarks) bitmap(icon *platform.MenuIcon, enabled bool) uintptr {
	var color uint32
	switch {
	case k.b.isDark() && !highContrastOn():
		color = darkMenuText
		if !enabled {
			color = darkMenuDisabled
		}
	case enabled:
		color = sysColor(colorMenuText)
	default:
		color = sysColor(colorGrayText)
	}
	hdr := bitmapInfoHeader{Width: int32(icon.W), Height: -int32(icon.H), Planes: 1, BitCount: 32}
	hdr.Size = uint32(unsafe.Sizeof(hdr))
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&hdr)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return 0
	}
	px := unsafe.Slice((*uint32)(bits), icon.W*icon.H)
	c := dibColor(color)
	for i, a := range icon.Mask {
		px[i] = uint32(a)<<24 | blend(c, 0, float64(a)/255)
	}
	return bmp
}

// drawMenuIcon draws icon in color at the left of box, centered between its
// top and bottom.
func drawMenuIcon(dc uintptr, box rect, icon *platform.MenuIcon, color uint32) {
	n := box.Right - box.Left
	y := box.Top + (box.Bottom-box.Top-n)/2
	img := newBitmap(dc, n, n)
	if img == nil {
		return
	}
	defer img.free()
	procBitBlt.Call(img.dc, 0, 0, uintptr(n), uintptr(n), dc, uintptr(box.Left), uintptr(y), srcCopy|noMirrorBitmap)
	procGdiFlush.Call()
	c := dibColor(color)
	scale := float64(icon.W) / float64(n)
	at := func(x, y int) float64 {
		x, y = min(max(x, 0), icon.W-1), min(max(y, 0), icon.H-1)
		return float64(icon.Mask[y*icon.W+x]) / 255
	}
	for j := range int(n) {
		for i := range int(n) {
			// Bilinear, where the menu's scale is not the window's.
			fx, fy := (float64(i)+0.5)*scale-0.5, (float64(j)+0.5)*scale-0.5
			x0, y0 := int(fx+1)-1, int(fy+1)-1
			tx, ty := fx-float64(x0), fy-float64(y0)
			top := at(x0, y0)*(1-tx) + at(x0+1, y0)*tx
			bottom := at(x0, y0+1)*(1-tx) + at(x0+1, y0+1)*tx
			p := &img.px[j*int(n)+i]
			*p = blend(c, *p, top*(1-ty)+bottom*ty)
		}
	}
	procBitBlt.Call(dc, uintptr(box.Left), uintptr(y), uintptr(n), uintptr(n), img.dc, 0, 0, srcCopy|noMirrorBitmap)
}

func (k *winMarks) track(owner uintptr) func() uint16 {
	if k.hook != 0 {
		return func() uint16 { return 0 }
	}
	k.hook, _, _ = procSetWindowsHookExW.Call(whMsgFilter, k.callback, 0, uintptr(currentThreadID()))
	// An input method would take the letters to compose text, which a menu
	// takes none of: it has none while the menus show.
	focus, _, _ := procGetFocus.Call()
	if focus == 0 {
		focus = owner
	}
	ime, _, _ := procImmAssociateContext.Call(focus, 0)
	return func() uint16 {
		procUnhookWindowsHookEx.Call(k.hook)
		chosen := k.chosen
		k.hook, k.shown, k.chosen = 0, nil, 0
		if ime != 0 {
			procImmAssociateContext.Call(focus, ime)
		}
		return chosen
	}
}

// filter is the hook of the menu loop's messages.
func (k *winMarks) filter(code, wp, lp uintptr) uintptr {
	if int32(code) == msgfMenu {
		if m := (*msg)(native(lp)); m.Message == wmKeyDown && k.press(m) {
			return 1
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, code, wp, lp)
	return r
}

// press takes a letter's key, and chooses the item of the letter in the
// innermost menu, or opens its submenu.
func (k *winMarks) press(m *msg) bool {
	key := rune(m.WParam)
	down := func(vk uintptr) bool {
		r, _, _ := procGetKeyState.Call(vk)
		return int16(r) < 0
	}
	if key < 'A' || key > 'Z' || len(k.shown) == 0 || down(vkControl) || down(vkMenu) {
		return false
	}
	h := k.shown[len(k.shown)-1]
	mm := k.menus[h]
	if mm == nil {
		return false
	}
	it := mm.m.ItemForLetter(key)
	if it == nil {
		// The letter of a disabled item does nothing.
		return slices.ContainsFunc(mm.items, func(it *platform.MenuItem) bool { return it.Letter == key })
	}
	target, from := slices.Index(mm.items, it), -1
	if it.Submenu == nil {
		// Not with the menu's keys, which would go to the menu below
		// while the pointer alone opened this one.
		id, _, _ := procGetMenuItemID.Call(h, uintptr(target))
		k.chosen = uint16(id)
		procEndMenu.Call()
		return true
	}
	for i := range mm.items {
		if state, _, _ := procGetMenuState.Call(h, uintptr(i), mfByPosition); state&mfHilite != 0 {
			from = i
		}
	}
	// The arrows move to the next item past separators, from the one
	// highlighted; Down to the first when none is.
	for i := from + 1; i <= target; i++ {
		if mm.items[i].Type != platform.MenuItemSeparator {
			postMessage(m.HWnd, wmKeyDown, vkDown, 0)
		}
	}
	for i := target; i < from; i++ {
		if mm.items[i].Type != platform.MenuItemSeparator {
			postMessage(m.HWnd, wmKeyDown, vkUp, 0)
		}
	}
	postMessage(m.HWnd, wmKeyDown, vkReturn, 0)
	return true
}

func (k *winMarks) opened(h uintptr) { k.shown = append(k.shown, h) }

func (k *winMarks) closed(h uintptr) {
	k.shown = slices.DeleteFunc(k.shown, func(x uintptr) bool { return x == h })
}

func (k *winMarks) drop(owner int) {
	for h, mm := range k.menus {
		if mm.owner != owner {
			continue
		}
		for _, bmp := range mm.bitmaps {
			procDeleteObject.Call(bmp)
		}
		delete(k.menus, h)
	}
}
