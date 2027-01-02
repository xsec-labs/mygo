//go:build windows && (amd64 || arm64)

package windows

import (
	"strings"
	"testing"
	"unsafe"
)

// TestEnvOptionsArguments checks that the options object gives the
// environment the arguments it holds, beside its language.
func TestEnvOptionsArguments(t *testing.T) {
	// ICoreWebView2EnvironmentOptions, from envOptionsVtbl.
	const (
		getAdditionalBrowserArguments = 3
		getLanguage                   = 5
	)
	for _, tt := range []struct {
		name, language, args string
	}{
		{"arguments only", "", "--remote-debugging-port=0"},
		{"language only", "fr", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			options := newEnvOptions(tt.language, tt.args)
			defer release(options)
			for _, getter := range []struct {
				name  string
				index int
				want  string
			}{
				{"AdditionalBrowserArguments", getAdditionalBrowserArguments, tt.args},
				{"Language", getLanguage, tt.language},
			} {
				var p uintptr
				if hr := comCall(options, getter.index, uintptr(unsafe.Pointer(&p))); failed(hr) {
					t.Fatal(hresultError("get_"+getter.name, hr))
				}
				if getter.want == "" && p != 0 {
					t.Errorf("get_%s returned a string for no value", getter.name)
				}
				if got := takeWstr(p); got != getter.want {
					t.Errorf("get_%s = %q, want %q", getter.name, got, getter.want)
				}
			}
		})
	}
}

// TestChromiumLanguage checks the tags WebView2's browser is given for
// Chinese, which Chromium names by region.
func TestChromiumLanguage(t *testing.T) {
	for tag, want := range map[string]string{
		"zh-Hans":    "zh-CN",
		"zh-Hant":    "zh-TW",
		"zh-Hant-HK": "zh-HK",
		"zh-TW":      "zh-TW",
		"zh-Hans-SG": "zh-CN",
		"zh":         "zh-CN",
		"en-GB":      "en-GB",
		"sr-Latn":    "sr-Latn",
	} {
		if got := chromiumLanguage(tag); got != want {
			t.Errorf("chromiumLanguage(%q) = %q, want %q", tag, got, want)
		}
	}
}

// TestBrowserArguments checks the arguments WebView2's browser is given for
// the options of the first page: none for neither, and both sets for both.
func TestBrowserArguments(t *testing.T) {
	for _, tt := range []struct {
		unthrottled, autoplay bool
		want                  string
	}{
		{false, false, ""},
		{true, false, unthrottledArguments},
		{false, true, "--autoplay-policy=no-user-gesture-required"},
		{true, true, unthrottledArguments + " --autoplay-policy=no-user-gesture-required"},
	} {
		if got := browserArguments(tt.unthrottled, tt.autoplay); got != tt.want {
			t.Errorf("browserArguments(%v, %v) = %q, want %q", tt.unthrottled, tt.autoplay, got, tt.want)
		}
	}
}

// TestEnvOptionsBrowserArguments checks that the environment is created with
// the switch that keeps WebRTC from sending UDP to arbitrary hosts, with and
// without a language and further arguments, since an untrusted page's peer
// connection is a way out that its CSP does not cover.
func TestEnvOptionsBrowserArguments(t *testing.T) {
	for _, tt := range []struct{ language, args string }{{"", ""}, {"en-US", ""}, {"", "--remote-debugging-port=0"}} {
		o := newEnvOptions(tt.language, environmentArguments(tt.args))
		var p uintptr
		// get_AdditionalBrowserArguments is the first method after IUnknown.
		if hr := comCall(o, 3, uintptr(unsafe.Pointer(&p))); failed(hr) {
			t.Fatalf("%+v: get_AdditionalBrowserArguments failed: %#x", tt, hr)
		}
		got := takeWstr(p)
		release(o)
		if !strings.Contains(got, "--webrtc-ip-handling-policy=disable_non_proxied_udp") || !strings.HasSuffix(got, tt.args) {
			t.Errorf("%+v: browser arguments %q do not disable non-proxied WebRTC UDP, or lose the others", tt, got)
		}
	}
}
