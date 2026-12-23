package agent

import "errors"

// ForbiddenTool reports tool activity outside fazai's approved set. It is deliberately empty:
// adapters interrupt or kill the backend before emitting it, and raw tool names, arguments or
// results are child-controlled diagnostics that must never reach the controller or history.
type ForbiddenTool struct{}

func (ForbiddenTool) agentEvent() {}

// ImageLost reports that the backend dropped a screenshot its API refused and goes on without it.
type ImageLost struct{}

func (ImageLost) agentEvent() {}

// ErrForbiddenTool terminates a turn after ForbiddenTool. Its fixed text is safe to surface;
// adapters return it instead of forwarding the backend's diagnostic.
var ErrForbiddenTool = errors.New("agent: forbidden tool activity was stopped")
