//go:build js

package web

import (
	"slices"
	"syscall/js"

	"github.com/egoist/mygo/internal/platform"
)

// iconCSS shows an item's icon, its mask filled with the color of the
// item's text.
const iconCSS = `.mygo-menu-item>.icon{flex:none;width:16px;height:16px;margin-right:-8px;
-webkit-mask-size:100% 100%;mask-size:100% 100%}`

// menuMarks shows the icons of menu items and takes their letters.
type menuMarks interface {
	// row adds the icon and the letter of it, an item of m, to its row.
	row(row js.Value, m *platform.Menu, it *platform.MenuItem)
	// press takes a key pressed while the menus of p show.
	press(p *popup, e js.Value, choose func(int))
}

func (b *Backend) EnableMenuMarks() {
	if b.marks == nil {
		b.marks = &webMarks{masks: map[*platform.MenuIcon]string{}}
	}
}

type webMarks struct {
	styled bool
	masks  map[*platform.MenuIcon]string // the data URLs of the masks shown
}

func (k *webMarks) row(row js.Value, m *platform.Menu, it *platform.MenuItem) {
	doc := js.Global().Get("document")
	if !k.styled {
		k.styled = true
		style := doc.Call("createElement", "style")
		style.Set("textContent", iconCSS)
		doc.Get("head").Call("appendChild", style)
	}
	if m.HasIcons() && !it.Heading() {
		icon := doc.Call("createElement", "span")
		icon.Set("className", "icon")
		icon.Call("setAttribute", "aria-hidden", "true")
		if it.Icon != nil {
			url := "url(" + k.mask(it.Icon) + ")"
			st := icon.Get("style")
			st.Set("backgroundColor", "currentColor")
			st.Set("webkitMaskImage", url)
			st.Set("maskImage", url)
		}
		row.Call("insertBefore", icon, row.Get("firstChild"))
	}
	if it.Letter == 0 || it.Accelerator != "" {
		return
	}
	// Where a shortcut shows, which is empty, or before a submenu's chevron.
	if it.Submenu == nil {
		row.Get("lastChild").Set("textContent", string(it.Letter))
		return
	}
	letter := doc.Call("createElement", "span")
	letter.Set("className", "accel")
	letter.Set("textContent", string(it.Letter))
	row.Call("insertBefore", letter, row.Get("lastChild"))
}

// mask returns the data URL of an image of icon's coverage.
func (k *webMarks) mask(icon *platform.MenuIcon) string {
	if url, ok := k.masks[icon]; ok {
		return url
	}
	canvas := js.Global().Get("document").Call("createElement", "canvas")
	canvas.Set("width", icon.W)
	canvas.Set("height", icon.H)
	ctx := canvas.Call("getContext", "2d")
	img := ctx.Call("createImageData", icon.W, icon.H)
	pix := make([]byte, len(icon.Mask)*4)
	for i, a := range icon.Mask {
		pix[i*4+3] = a
	}
	js.CopyBytesToJS(img.Get("data"), pix)
	ctx.Call("putImageData", img, 0, 0)
	url := canvas.Call("toDataURL").String()
	k.masks[icon] = url
	return url
}

// press chooses the item of a letter's key in the innermost menu shown,
// opening the submenu of one. The page takes no letters while menus show.
func (k *webMarks) press(p *popup, e js.Value, choose func(int)) {
	if e.Get("ctrlKey").Bool() || e.Get("altKey").Bool() || e.Get("metaKey").Bool() || len(p.shown) == 0 {
		return
	}
	// The letter the layout types, else the one of the key's place, which
	// a layout of another script and an input method leave.
	var r rune
	if key := e.Get("key").String(); len(key) == 1 {
		r = platform.MenuLetter(rune(key[0]))
	}
	if code := e.Get("code").String(); r == 0 && len(code) == 4 && code[:3] == "Key" {
		r = platform.MenuLetter(rune(code[3]))
	}
	if r == 0 {
		return
	}
	marked := slices.ContainsFunc(p.shown, func(s shownMenu) bool {
		return slices.ContainsFunc(s.m.Items, func(it *platform.MenuItem) bool { return it.Letter != 0 })
	})
	if !marked {
		return
	}
	e.Call("preventDefault")
	e.Call("stopPropagation")
	s := p.shown[len(p.shown)-1]
	it := s.m.ItemForLetter(r)
	if it == nil || e.Get("repeat").Bool() {
		return
	}
	if it.Submenu != nil {
		s.enter[it]()
		return
	}
	choose(it.ID)
	p.done = true
}
