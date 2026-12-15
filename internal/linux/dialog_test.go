//go:build linux && (amd64 || arm64)

package linux

import (
	"errors"
	"reflect"
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// Any response but accept is a cancel: the Cancel button and Escape end the
// dialog with GTK_RESPONSE_CANCEL, the window's close button with
// GTK_RESPONSE_DELETE_EVENT. Accept with nothing selected is not a cancel.
func TestOpenResultSeparatesCancelFromNothingSelected(t *testing.T) {
	const gtkResponseCancel, gtkResponseDeleteEvent = -6, -4
	picked := []string{"/home/u/a.bin"}
	cases := []struct {
		name      string
		response  int32
		selected  []string
		wantPaths []string
		wantErr   error
	}{
		{"Cancel button or Escape", gtkResponseCancel, picked, nil, platform.ErrDialogCanceled},
		{"window close button", gtkResponseDeleteEvent, nil, nil, platform.ErrDialogCanceled},
		{"accepted with a file", gtkResponseAccept, picked, picked, nil},
		{"accepted with nothing selected", gtkResponseAccept, nil, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			paths, err := openResult(c.response, c.selected)
			if !errors.Is(err, c.wantErr) || !reflect.DeepEqual(paths, c.wantPaths) {
				t.Fatalf("openResult(%d) = %q, %v; want %q, %v", c.response, paths, err, c.wantPaths, c.wantErr)
			}
		})
	}
}
