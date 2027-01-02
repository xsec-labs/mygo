//go:build linux && (amd64 || arm64)

package linux

import (
	"sync"

	"github.com/ebitengine/purego"

	"github.com/egoist/mygo/internal/platform"
)

// A GTK menu item shows no shortcut outside a menu bar's accelerators, so
// those of a context menu with icons or letters show, dimmed at the end,
// the shortcut or else the letter, in the box that holds the icon and the
// label (menuicon.go). Menus without either are built as ever.

// menuMarks shows what ends the items of context menus and takes their
// letters.
type menuMarks interface {
	// end adds what shows at the end of it to its widget, and the room of an
	// icon to an item without one in a menu with icons.
	end(n *nativeItem, it *platform.MenuItem, column bool)
	// menu takes the letters of the menu m, filled into shell as widgets.
	menu(shell ptr, m *platform.Menu, widgets []ptr)
}

func (b *Backend) EnableMenuMarks() {
	if b.marks == nil {
		b.marks = &gtkMarks{levels: map[ptr]menuLevel{}}
	}
}

type menuLevel struct {
	m       *platform.Menu
	widgets []ptr // those of m.Items
}

type gtkMarks struct {
	levels map[ptr]menuLevel // by GtkMenu

	once                  sync.Once
	cbKey, cbMenuGone     ptr
	labelNew              func(text *byte) ptr
	labelSetXalign        func(label ptr, x float32)
	getParent             func(w ptr) ptr
	selectedItem, submenu func(w ptr) ptr
	activateItem          func(shell, item ptr, forceDeactivate bool)
	selectItem            func(shell, item ptr)
	bindingsActivate      func(object ptr, keyval, mods uint32) bool
	acceleratorLabel      func(keyval, mods uint32) ptr
	direction             func(w ptr) int32
}

func (g *gtkMarks) load() {
	g.once.Do(func() {
		t := libGTK
		mustBind(t, &g.labelNew, "gtk_label_new")
		mustBind(t, &g.labelSetXalign, "gtk_label_set_xalign")
		mustBind(t, &g.getParent, "gtk_widget_get_parent")
		mustBind(t, &g.selectedItem, "gtk_menu_shell_get_selected_item")
		mustBind(t, &g.submenu, "gtk_menu_item_get_submenu")
		mustBind(t, &g.activateItem, "gtk_menu_shell_activate_item")
		mustBind(t, &g.selectItem, "gtk_menu_shell_select_item")
		mustBind(t, &g.bindingsActivate, "gtk_bindings_activate")
		mustBind(t, &g.acceleratorLabel, "gtk_accelerator_get_label")
		mustBind(t, &g.direction, "gtk_widget_get_direction")
		g.cbMenuGone = purego.NewCallback(func(widget, data ptr) { delete(g.levels, widget) })
		// The keys of an open menu go to the innermost menu, and on to its
		// parent while it selects nothing.
		g.cbKey = purego.NewCallback(func(menu, event, data ptr) bool {
			// GdkEventKey: state 24, keyval 28.
			if field[uint32](event, 24)&modifierMask&^1 != 0 { // but Shift
				return false
			}
			return g.press(menu, rune(gdkKeyvalToUnicode(field[uint32](event, 28))))
		})
	})
}

// press chooses the item that r is the letter of, in the innermost menu
// open under menu.
func (g *gtkMarks) press(menu ptr, r rune) bool {
	for {
		item := g.selectedItem(menu)
		if item == 0 {
			break
		}
		sub := g.submenu(item)
		if sub == 0 || !gtkWidgetGetVisible(sub) {
			break
		}
		menu = sub
	}
	level, ok := g.levels[menu]
	if !ok {
		return false
	}
	it := level.m.ItemForLetter(r)
	if it == nil {
		return false
	}
	for i, x := range level.m.Items {
		if x != it {
			continue
		}
		item := level.widgets[i]
		if it.Submenu == nil {
			g.activateItem(menu, item, true)
			return true
		}
		// As the arrow key that opens a submenu does.
		g.selectItem(menu, item)
		key := uint32(0xff53)       // GDK_KEY_Right
		if g.direction(menu) == 2 { // GTK_TEXT_DIR_RTL
			key = 0xff51 // GDK_KEY_Left
		}
		g.bindingsActivate(menu, key, 0)
	}
	return true
}

func (g *gtkMarks) end(n *nativeItem, it *platform.MenuItem, column bool) {
	g.load()
	loadMenuIcons()
	image, label := menuItemImage(n)
	if image == 0 {
		return
	}
	if it.Icon == nil && column && !it.Heading() {
		gtkWidgetSetSizeRequest(image, platform.MenuIconSize, platform.MenuIconSize)
		gtkWidgetSetVisible(image, true)
	}
	g.labelSetXalign(label, 0)
	if text := g.endText(it); text != "" {
		l := g.labelNew(cs(text))
		g.labelSetXalign(l, 1)
		gtkStyleContextAddClass(gtkWidgetGetStyleContext(l), cs("dim-label"))
		gtkBoxPackStart(g.getParent(label), l, false, false, 12)
		gtkWidgetShow(l)
	}
}

// endText is what shows at the end of it: its shortcut, else its letter.
func (g *gtkMarks) endText(it *platform.MenuItem) string {
	if it.Accelerator != "" {
		if key, mods, ok := gtkAccelerator(it.Accelerator); ok {
			p := g.acceleratorLabel(key, mods)
			defer gFree(p)
			return goStr(p)
		}
	}
	if it.Letter != 0 {
		return string(it.Letter)
	}
	return ""
}

func (g *gtkMarks) menu(shell ptr, m *platform.Menu, widgets []ptr) {
	g.load()
	g.levels[shell] = menuLevel{m: m, widgets: widgets}
	connect(shell, "destroy", g.cbMenuGone, 0)
	connect(shell, "key-press-event", g.cbKey, 0)
}
