package main

// Part A (backend lead) owns this file: build the real orchestrator here.

import (
	"context"
	"errors"

	"github.com/nathabonfim59/fazai/internal/core"
)

func newCore(ctx context.Context, overlay core.Overlay, opts daemonOptions) (corePart, error) {
	return nil, errors.New("the orchestrator is not built yet; run `fazai --demo`")
}
