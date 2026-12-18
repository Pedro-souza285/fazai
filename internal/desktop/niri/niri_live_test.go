package niri

import (
	"context"
	"os"
	"testing"
)

// TestLiveNiriRead lists windows on the running niri (read-only). FAZAI_LIVE_NIRI=1.
func TestLiveNiriRead(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_NIRI") != "1" {
		t.Skip("set FAZAI_LIVE_NIRI=1")
	}
	c := &Client{}
	ws, err := c.List(context.Background())
	if err != nil || len(ws) == 0 {
		t.Fatalf("list: %v %d", err, len(ws))
	}
	out, err := c.FocusedOutput(context.Background())
	t.Logf("%d windows, focused output %q (%v); first %+v", len(ws), out, err, ws[0])
}
