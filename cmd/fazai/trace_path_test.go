package main

import "testing"

func TestCheckWindowsTraceDir(t *testing.T) {
	ok := map[string]string{
		`C:\Users\me\traces`:    `C:\Users\me\traces`,
		`c:/Users/me/traces/`:   `c:\Users\me\traces`,
		`D:\fazai traces\run\\`: `D:\fazai traces\run`,
		`E:\a.b\c`:              `E:\a.b\c`,
	}
	for in, want := range ok {
		got, err := checkWindowsTraceDir(in)
		if err != nil || got != want {
			t.Errorf("checkWindowsTraceDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		``, `C:`, `C:\`, `C:/`, `C:traces`, `traces`, `\traces`, `1:\x`,
		`\\server\share\traces`, `\\?\C:\traces`, `\\.\pipe\traces`, `//server/share/x`,
		`C:\a\..\b`, `C:\a\.\b`, `C:\a\..`, `C:\a\\b`, `C:\\a`,
		`C:\CON\x`, `C:\a\nul.txt`, `C:\a\COM1`, `C:\a\b:stream`, `C:\a\b.`, `C:\a\b `, `C:\a\b*`, "C:\\a\\b\x01",
	} {
		if got, err := checkWindowsTraceDir(in); err == nil {
			t.Errorf("checkWindowsTraceDir(%q) accepted as %q", in, got)
		}
	}
}

func TestCheckUnixTraceDir(t *testing.T) {
	ok := map[string]string{
		"/tmp/traces":    "/tmp/traces",
		"/tmp//traces/":  "/tmp/traces",
		"/home/u/.trace": "/home/u/.trace",
	}
	for in, want := range ok {
		got, err := checkUnixTraceDir(in)
		if err != nil || got != want {
			t.Errorf("checkUnixTraceDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "/", "//", "traces", "./traces", "/a/../b", "/a/./b", "/a/.."} {
		if got, err := checkUnixTraceDir(in); err == nil {
			t.Errorf("checkUnixTraceDir(%q) accepted as %q", in, got)
		}
	}
}
