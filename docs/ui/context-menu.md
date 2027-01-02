# Context menu

<!-- preview context-menu 180 -->

`ContextMenu` gives an element a menu of the system's, which opens where
the element is right-clicked (Control-clicked on macOS), and below it when
the menu key or Shift+F10 is pressed while it or one inside it has the
focus. The function builds the items when the menu opens, and runs again in
the frame after one was chosen, where its `Chosen` reports it:

```go
row.ContextMenu(func(m *ui.Menu) {
	if m.Item("Rename").Shortcut(0, ui.KeyF2).Chosen() {
		app.renaming = i
	}
	if m.Item("Pinned").Checked(note.pinned).Chosen() {
		note.pinned = !note.pinned
	}
	m.Submenu("Move to", func(m *ui.Menu) {
		for _, f := range app.folders {
			if m.Item(f.name).Chosen() {
				moveTo, moved = f, i
			}
		}
	})
	m.Separator()
	if m.Item("Delete").Disabled(note.locked).Chosen() {
		deleted = i
	}
})
```

The function runs as the element builds, in the loop building the rows:
a choice that takes the row out of the notes, as moving or deleting it,
notes it, for the change once the loop is done (see
[views](views.md#events-and-actions)).

## Items

- `Item(label)` adds an item; `Chosen` reports whether it was chosen.
- `Checked(on)` shows a check mark by it, as for a setting that choosing the
  item toggles.
- `Disabled(d)` grays it out: it cannot be chosen.
- `Shortcut(mods, key)` shows a key by it, as the shortcut that does the
  same. It only shows the key: handle it with `Shortcut` on the context or
  an element.
- `Icon(svg)` shows an icon before the label, 16 DIPs square, in the color of
  the menu's text. In a menu with icons, the items without one leave its room,
  except disabled items of a label alone, which head the items below them.
- `Letter(r)` has the item chosen by pressing that ASCII letter while its menu
  is open, and shows it at the item's right. It works on a submenu's item too,
  opening it. With `Shortcut` too, the shortcut shows and the letter still
  works.
- `Separator()` adds a line between groups of items, and
  `Submenu(label, build)` an item opening a submenu, which `build` fills.

```go
if m.Item("Rename").Icon(penIcon).Letter('R').Chosen() {
	app.renaming = i
}
```

A disabled item takes no letter, and of items sharing one the first enabled
one does. While submenus are open, the letters are those of the innermost,
except on macOS (below): give the items of a submenu other letters than
those of the menus above it. Give no letter to an action that can't be
undone.

Icons and letters differ by platform:

- **macOS** gives the item a key equivalent without modifiers, and an item
  with a submenu none, so a submenu's letter neither shows nor works. While
  a submenu is open, AppKit still takes the letters of the menus above it,
  and chooses their item.
- **Windows** draws the icon in the menus MyGo draws on Windows 11, and gives
  Windows 10's own items a bitmap; an input method is off while the menu
  shows, so that it takes no letter.
- **Linux** draws the items of a menu with icons or letters itself, which also
  show their shortcuts, as those of other Linux menus don't.
- **Browsers** draw both in the menu of the page, which takes the letters
  pressed while it shows.

Menus of apps that give no item an icon or a letter stay as they were, and
`mygo.Menu`, the application menu, window menus and trays have neither.

## Which element

The innermost element with a menu gets the click, as a row's button with a
menu of its own inside a row with another. [Text inputs](text-input.md)
have the editing commands of their platform's text fields, and selectable
[text](text.md) has Copy and Select All. `ContextMenu` on the input, the
text, or the `Selectable` container replaces that menu, and `EditItems`
adds those commands to a menu of one's own, acting on the text that was
clicked, as a chat message's text offers Reply above Copy:

```go
message.Selectable().ContextMenu(func(m *ui.Menu) {
	if m.Item("Reply").Chosen() {
		app.reply(msg)
	}
	m.Separator()
	m.EditItems()
})
```

The same menu opens below a button with `Element.Menu`: see
[menu button](menu-button.md). In tests, `tt.RightClick` opens a context
menu, which `tt.Menu` lists and `tt.ChooseMenuItem` chooses from;
`tt.MenuItemMarks` tells an item's icon and letter, and `tt.PressMenuLetter`
presses one.
