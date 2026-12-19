package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	minWaitSecs = 0.1
	maxWaitSecs = 30
)

func waitDef() *toolDef {
	return &toolDef{
		name: "wait",
		desc: "Pause for a short time, e.g. for an app to open or a page to load, then take a new screenshot. 0.1 to 30 seconds; the user can cancel at any time.",
		args: []argSpec{
			{name: "seconds", typ: "number", required: true, desc: "How long to wait, in seconds (0.1 to 30)"},
		},
		prepare: func(_ *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			secs := argFloat(args, "seconds")
			if secs < minWaitSecs || secs > maxWaitSecs {
				return Prepared{}, fmt.Errorf("tools: wait: seconds must be %g to %d, got %g", minWaitSecs, maxWaitSecs, secs)
			}
			d := time.Duration(secs * float64(time.Second))
			step := core.Step{Tool: "wait", Title: fmt.Sprintf("Waiting %g s", secs)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				t := time.NewTimer(d)
				defer t.Stop()
				select {
				case <-ctx.Done():
					return mcp.CallResult{}, ctx.Err()
				case <-t.C:
				}
				return textResult(fmt.Sprintf("Waited %g s.", secs)), nil
			}}, nil
		},
	}
}
