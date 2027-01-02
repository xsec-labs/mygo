package markdown

import (
	"image"
	"testing"

	"github.com/egoist/mygo/internal/wait"
	"github.com/egoist/mygo/uiv0"
)

// A loaded image is a button that OnImage handles, by the pointer and the
// keyboard; without OnImage it is a picture that takes neither.
func TestViewImageClicks(t *testing.T) {
	bitmap := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 40, 30)))
	load := func(string) (ui.ImageSource, error) { return bitmap, nil }
	var srcs []ui.ImageSource
	var alts []string
	for _, clickable := range []bool{true, false} {
		o := &Options{LoadImage: load}
		if clickable {
			o.OnImage = func(src ui.ImageSource, alt string) { srcs, alts = append(srcs, src), append(alts, alt) }
		}
		srcs, alts = nil, nil
		tt := ui.NewTester(func(c *ui.Context) { View(c, "![shot](a.png)", o) }, 300, 200)
		var box ui.Rect
		wait.Until(t, "the image to load", func() bool {
			tt.Frame()
			var ok bool
			box, ok = tt.Find("shot")
			return ok && box.H == 30
		})
		x, y := box.X+box.W/2, box.Y+box.H/2
		tt.Move(x, y)
		if got, want := tt.Cursor() == ui.CursorPointer, clickable; got != want {
			t.Errorf("clickable %v: pointing hand %v", clickable, got)
		}
		tt.ClickAt(x, y)
		tt.Key(0, ui.KeyEnter)
		want := 0
		if clickable {
			want = 2 // the click, then Enter on what the click focused
		}
		if len(srcs) != want {
			t.Fatalf("clickable %v: OnImage ran %d times, want %d", clickable, len(srcs), want)
		}
		for i := range srcs {
			if srcs[i] != ui.ImageSource(bitmap) || alts[i] != "shot" {
				t.Errorf("OnImage got %v %q", srcs[i], alts[i])
			}
		}
	}
}
