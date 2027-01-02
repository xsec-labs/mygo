//go:build js

package web

import (
	"encoding/base64"
	"slices"
	"syscall/js"

	"github.com/egoist/mygo/internal/platform"
)

// iconCSS shows an item's icon.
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
		b.marks = &webMarks{}
	}
}

type webMarks struct {
	styled bool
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
			url := "url(data:image/png;base64," + base64.StdEncoding.EncodeToString(it.Icon.PNG) + ")"
			st := icon.Get("style")
			if it.Icon.Template {
				// Its coverage, filled with the color of the item's text.
				st.Set("backgroundColor", "currentColor")
				st.Set("webkitMaskImage", url)
				st.Set("maskImage", url)
			} else {
				st.Set("backgroundImage", url)
				st.Set("backgroundSize", "contain")
			}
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
