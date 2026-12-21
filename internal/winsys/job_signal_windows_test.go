package winsys

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
)

// This file uses only the API that existed before Drain waited on process handles, so it can be
// run on its own against the older code to show the failure.

// A drained job's processes have exited, not just left the job's count: their handles are
// signaled and their working directory can be removed at once. Several rounds, because the
// window between the two is short.
func TestDrainWaitsUntilProcessesHaveExited(t *testing.T) {
	for _, first := range []string{"drain", "terminate"} {
		t.Run(first, func(t *testing.T) {
			for round := range 5 {
				dir := filepath.Join(t.TempDir(), "cwd")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				c := helperCmd(t, "spawn")
				c.Dir = dir // the descendant inherits it
				out, err := c.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				p := startInJob(t, c, Contained)
				child := openPid(t, readPid(t, bufio.NewReader(out)))
				if exitedWithin(t, child, 0) {
					t.Fatalf("round %d: the descendant ended on its own", round)
				}
				if first == "terminate" {
					if err := p.Terminate(); err != nil {
						t.Fatalf("round %d: Terminate: %v", round, err)
					}
				}
				if drained, err := p.Job().Drain(); !drained || err != nil {
					t.Fatalf("round %d: Drain = %v, %v; want drained", round, drained, err)
				}
				if !exitedWithin(t, child, 0) {
					t.Errorf("round %d: the descendant's handle was not signaled when Drain returned", round)
				}
				if err := os.Remove(dir); err != nil {
					t.Errorf("round %d: remove the working directory right after Drain: %v", round, err)
				}
			}
		})
	}
}
