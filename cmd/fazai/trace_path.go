package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// checkWindowsTraceDir validates FAZAI_TRACE_DIR as written, before any cleaning could fold a
// ".." or a device name away: a drive letter, a colon, a separator, then plain names
// (winsys.CheckWindowsName: no dot elements, streams, wildcards, trailing dots or spaces, or DOS
// device names). UNC, \\?\ and \\.\ paths, drive-relative paths and empty elements are refused.
// Trailing separators are allowed. It returns the path with backslashes. It is pure, so it is
// tested on every platform.
func checkWindowsTraceDir(raw string) (string, error) {
	bad := func(why string) error {
		return fmt.Errorf("%s must be a folder on a local drive such as C:\\Users\\you\\traces, not %q: %s", traceEnv, raw, why)
	}
	if len(raw) < 3 || !isASCIILetter(raw[0]) || raw[1] != ':' || !isWindowsSep(raw[2]) {
		return "", bad("it does not start with a drive letter, a colon and a separator")
	}
	rest := strings.TrimRight(raw[3:], `\/`)
	if rest == "" {
		return "", bad("a drive root is not a trace folder")
	}
	elems := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
	if strings.Join(elems, `\`) != strings.ReplaceAll(rest, "/", `\`) {
		return "", bad("it has an empty path element")
	}
	for _, e := range elems {
		if err := winsys.CheckWindowsName(e); err != nil {
			return "", bad(err.Error())
		}
	}
	return raw[:2] + `\` + strings.Join(elems, `\`), nil
}

// checkUnixTraceDir requires an absolute path without dot elements, so the folder checked is the
// one written.
func checkUnixTraceDir(raw string) (string, error) {
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("%s must be an absolute path, not %q", traceEnv, raw)
	}
	elems := strings.FieldsFunc(raw, func(r rune) bool { return r == '/' })
	if len(elems) == 0 {
		return "", errors.New(traceEnv + " cannot be /")
	}
	for _, e := range elems {
		if e == "." || e == ".." {
			return "", fmt.Errorf("%s must not contain . or .. elements: %q", traceEnv, raw)
		}
	}
	return "/" + strings.Join(elems, "/"), nil
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isWindowsSep(c byte) bool { return c == '\\' || c == '/' }
