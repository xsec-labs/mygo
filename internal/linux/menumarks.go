//go:build linux && (amd64 || arm64)

package linux

import (
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/egoist/mygo/internal/platform"
)

// GTK 3 menu items have a label and no more, so those of a menu with icons
// or letters show a box of their own: the icon, the label and, dimmed at
// the end, the shortcut or else the letter. Menus without either are built
// as ever.

// menuMarks draws the icons of menu items and takes their letters.
type menuMarks interface {
	// item returns the widget of it, in a menu with icons where column is
	// set, and whether it is a check item.
	item(it *platform.MenuItem, column bool) (ptr, bool)
	// menu takes the letters of the menu m, filled into shell as widgets.
	menu(shell ptr, m *platform.Menu, widgets []ptr)
	// label returns the label of an item that item made, or "".
	label(widget ptr) string
}

func (b *Backend) EnableMenuMarks() {
	if b.marks == nil {
		b.marks = &gtkMarks{
			levels: map[ptr]menuLevel{},
			labels: map[ptr]string{},
			icons:  map[ptr]ptr{},
		}
	}
}

type menuLevel struct {
	m       *platform.Menu
	widgets []ptr // those of m.Items
}

type gtkMarks struct {
	levels map[ptr]menuLevel // by GtkMenu
	labels map[ptr]string    // by GtkMenuItem
	icons  map[ptr]ptr       // the cairo surfaces of icons, by drawing area

	once                                  sync.Once
	cbDraw, cbKey, cbMenuGone, cbItemGone ptr
	cbIconGone                            ptr
	itemNew, checkItemNew                 func() ptr
	labelNew                              func(text *byte) ptr
	labelSetXalign                        func(label ptr, x float32)
	setValign                             func(w ptr, align int32)
	selectedItem, submenu                 func(w ptr) ptr
	activateItem                          func(shell, item ptr, forceDeactivate bool)
	selectItem                            func(shell, item ptr)
	bindingsActivate                      func(object ptr, keyval, mods uint32) bool
	acceleratorLabel                      func(keyval, mods uint32) ptr
	direction                             func(w ptr) int32
	contextState                          func(ctx ptr) uint32
	contextColor                          func(ctx ptr, state uint32, color *gdkRGBA)
	sourceRGBA                            func(cr ptr, r, g, b, a float64)
	maskSurface                           func(cr, surface ptr, x, y float64)
	imageSurface                          func(format, width, height int32) ptr
	surfaceData                           func(s ptr) ptr
	surfaceStride                         func(s ptr) int32
	surfaceFlush, surfaceMarkDirty        func(s ptr)
}

func (g *gtkMarks) load() {
	g.once.Do(func() {
		loadSurface()
		t, c := libGTK, libCairo
		mustBind(t, &g.itemNew, "gtk_menu_item_new")
		mustBind(t, &g.checkItemNew, "gtk_check_menu_item_new")
		mustBind(t, &g.labelNew, "gtk_label_new")
		mustBind(t, &g.labelSetXalign, "gtk_label_set_xalign")
		mustBind(t, &g.setValign, "gtk_widget_set_valign")
		mustBind(t, &g.selectedItem, "gtk_menu_shell_get_selected_item")
		mustBind(t, &g.submenu, "gtk_menu_item_get_submenu")
		mustBind(t, &g.activateItem, "gtk_menu_shell_activate_item")
		mustBind(t, &g.selectItem, "gtk_menu_shell_select_item")
		mustBind(t, &g.bindingsActivate, "gtk_bindings_activate")
		mustBind(t, &g.acceleratorLabel, "gtk_accelerator_get_label")
		mustBind(t, &g.direction, "gtk_widget_get_direction")
		mustBind(t, &g.contextState, "gtk_style_context_get_state")
		mustBind(t, &g.contextColor, "gtk_style_context_get_color")
		mustBind(c, &g.sourceRGBA, "cairo_set_source_rgba")
		mustBind(c, &g.maskSurface, "cairo_mask_surface")
		mustBind(c, &g.imageSurface, "cairo_image_surface_create")
		mustBind(c, &g.surfaceData, "cairo_image_surface_get_data")
		mustBind(c, &g.surfaceStride, "cairo_image_surface_get_stride")
		mustBind(c, &g.surfaceFlush, "cairo_surface_flush")
		mustBind(c, &g.surfaceMarkDirty, "cairo_surface_mark_dirty")

		// An icon is drawn in the color of the item's text, which the
		// theme changes as the item is hovered or disabled.
		g.cbDraw = purego.NewCallback(func(widget, cr, data ptr) bool {
			s := g.icons[widget]
			if s == 0 {
				return false
			}
			ctx := gtkWidgetGetStyleContext(widget)
			var color gdkRGBA
			g.contextColor(ctx, g.contextState(ctx), &color)
			g.sourceRGBA(cr, color.R, color.G, color.B, color.A)
			g.maskSurface(cr, s, 0, 0)
			return false
		})
		g.cbIconGone = purego.NewCallback(func(widget, data ptr) {
			if s := g.icons[widget]; s != 0 {
				cairoSurfaceDestroy(s)
				delete(g.icons, widget)
			}
		})
		g.cbItemGone = purego.NewCallback(func(widget, data ptr) { delete(g.labels, widget) })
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

func (g *gtkMarks) item(it *platform.MenuItem, column bool) (ptr, bool) {
	g.load()
	var item ptr
	check := it.Type == platform.MenuItemCheckbox || it.Type == platform.MenuItemRadio
	if check {
		item = g.checkItemNew()
		gtkCheckMenuItemSetDrawAsRadio(item, it.Type == platform.MenuItemRadio)
	} else {
		item = g.itemNew()
	}
	box := gtkBoxNew(0, 8) // GTK_ORIENTATION_HORIZONTAL
	switch {
	case it.Icon != nil:
		gtkBoxPackStart(box, g.iconArea(it.Icon), false, false, 0)
	case column && !it.Heading():
		blank := gtkDrawingAreaNew()
		gtkWidgetSetSizeRequest(blank, 16, 16)
		gtkBoxPackStart(box, blank, false, false, 0)
	}
	label := g.labelNew(cs(it.Label))
	g.labelSetXalign(label, 0)
	gtkBoxPackStart(box, label, true, true, 0)
	if end := g.endText(it); end != "" {
		l := g.labelNew(cs(end))
		g.labelSetXalign(l, 1)
		gtkStyleContextAddClass(gtkWidgetGetStyleContext(l), cs("dim-label"))
		gtkBoxPackStart(box, l, false, false, 12)
	}
	gtkContainerAdd(item, box)
	g.labels[item] = it.Label
	connect(item, "destroy", g.cbItemGone, 0)
	return item, check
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

// iconArea returns a widget that draws icon.
func (g *gtkMarks) iconArea(icon *platform.MenuIcon) ptr {
	s := g.imageSurface(2, int32(icon.W), int32(icon.H)) // CAIRO_FORMAT_A8
	g.surfaceFlush(s)
	stride := int(g.surfaceStride(s))
	data := g.surfaceData(s)
	pix := unsafe.Slice(*(**byte)(unsafe.Pointer(&data)), stride*icon.H)
	for y := range icon.H {
		copy(pix[y*stride:][:icon.W], icon.Mask[y*icon.W:])
	}
	g.surfaceMarkDirty(s)
	scale := float64(icon.W) / float64(icon.Size)
	cairoSurfaceSetDeviceScale(s, scale, scale)

	area := gtkDrawingAreaNew()
	gtkWidgetSetSizeRequest(area, int32(icon.Size), int32(icon.Size))
	g.setValign(area, 3) // GTK_ALIGN_CENTER
	g.icons[area] = s
	connect(area, "draw", g.cbDraw, 0)
	connect(area, "destroy", g.cbIconGone, 0)
	return area
}

func (g *gtkMarks) menu(shell ptr, m *platform.Menu, widgets []ptr) {
	g.load()
	g.levels[shell] = menuLevel{m: m, widgets: widgets}
	connect(shell, "destroy", g.cbMenuGone, 0)
	connect(shell, "key-press-event", g.cbKey, 0)
}

func (g *gtkMarks) label(widget ptr) string { return g.labels[widget] }
