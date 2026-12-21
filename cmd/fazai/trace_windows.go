package main

import (
	"os"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// traceDir is the folder FAZAI_TRACE_DIR names, checked as written.
func traceDir(raw string) (string, error) { return checkWindowsTraceDir(raw) }

// createTraceFile creates dir\name exclusively, private from creation. dir (from traceDir: a
// drive path of plain names, never a root) is made with a protected DACL granting only the user
// when missing; an existing dir must already be private and not a reparse point. winsys verifies
// it through its handle and never changes its ACL. dir's parent is the user's choice and is not
// judged.
func createTraceFile(dir, name string) (*os.File, error) {
	i := strings.LastIndexByte(dir, '\\')
	path, err := winsys.MkdirPrivate(dir[:i+1], dir[i+1:])
	if err != nil {
		return nil, err
	}
	return winsys.CreatePrivateFile(path, name)
}
