package main

import (
	"strings"
	"testing"
)

// TestNsisDesktopShortcutText checks the finish page's checkbox text in each
// language of the installer: the installer of a Chinese app asks in Chinese.
func TestNsisDesktopShortcutText(t *testing.T) {
	got, err := nsisLanguageMacros([]appLanguage{{Tag: "en"}, {Tag: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`LangString MYGO_DESKTOP_SHORTCUT ${LANG_ENGLISH} "Create a desktop shortcut"`,
		`LangString MYGO_DESKTOP_SHORTCUT ${LANG_SIMPCHINESE} "创建桌面快捷方式"`,
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("nsisLanguageMacros =\n%s\nwant the line %s", got, want)
		}
	}
}
