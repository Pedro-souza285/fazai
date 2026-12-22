package ipc

import (
	"strings"
	"testing"
)

func TestNotRunningTextNamesTheService(t *testing.T) {
	if !strings.Contains(notRunningText, "systemctl") {
		t.Fatalf("Linux guidance lost systemctl: %q", notRunningText)
	}
}
