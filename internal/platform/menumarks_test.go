package platform

import "testing"

// Only a disabled item of a label alone heads the items below it: the others
// leave an icon's room in a menu with icons.
func TestHeading(t *testing.T) {
	for _, c := range []struct {
		name string
		item MenuItem
		want bool
	}{
		{"a label alone", MenuItem{}, true},
		{"enabled", MenuItem{Enabled: true}, false},
		{"with an icon", MenuItem{Icon: &MenuIcon{}}, false},
		{"with a letter", MenuItem{Letter: 'R'}, false},
		{"with a submenu", MenuItem{Submenu: &Menu{}}, false},
		{"with a shortcut", MenuItem{Accelerator: "Ctrl+S"}, false},
	} {
		c.item.Label = "Item"
		if got := c.item.Heading(); got != c.want {
			t.Errorf("%s: Heading() = %v, want %v", c.name, got, c.want)
		}
	}
}
