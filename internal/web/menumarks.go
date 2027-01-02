//go:build js

package web

import (
	"slices"
	"syscall/js"

	"github.com/egoist/mygo/internal/platform"
)

// menuMarks shows the letters of menu items and takes them. Browsers show no
// icons.
type menuMarks interface {
	// row adds the letter of it to its row.
	row(row js.Value, it *platform.MenuItem)
	// press takes a key pressed while the menus of p show.
	press(p *popup, e js.Value, choose func(int))
}

func (b *Backend) EnableMenuMarks() {
	if b.marks == nil {
		b.marks = &webMarks{}
	}
}

type webMarks struct{}

func (k *webMarks) row(row js.Value, it *platform.MenuItem) {
	if it.Letter == 0 || it.Accelerator != "" {
		return
	}
	// Where a shortcut shows, which is empty, or before a submenu's chevron.
	if it.Submenu == nil {
		row.Get("lastChild").Set("textContent", string(it.Letter))
		return
	}
	letter := js.Global().Get("document").Call("createElement", "span")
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
