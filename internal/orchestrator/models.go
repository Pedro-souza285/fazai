package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
)

// modelCacheTTL is short enough to notice a CLI update or login change, while keeping a
// settings dialog from starting one CLI query per redraw.
const modelCacheTTL = time.Minute

// modelErrorRunes keeps one CLI failure readable in the picker after SanitizeDiag has
// redacted credentials and raw blobs.
const modelErrorRunes = 120

type modelCacheEntry struct {
	at     time.Time
	models []core.ModelInfo
}

// modelFetch is one in-flight CLI query. Waiters share it, but every caller receives its own
// copy of the result.
type modelFetch struct {
	done   chan struct{}
	models []core.ModelInfo
	err    error
}

var errModelListingUnavailable = errors.New("model listing isn't available")

type unknownModelAgentError struct{ kind core.AgentKind }

func (e unknownModelAgentError) Error() string { return "unknown agent" }

func knownModelAgent(kind core.AgentKind) bool {
	switch kind {
	case core.AgentClaude, core.AgentCodex, core.AgentOpenCode:
		return true
	}
	return false
}

// ListModels asks for one agent's models without blocking the caller. Every request publishes
// its own answer, even when it shares an in-flight query or uses the cache.
func (c *Controller) ListModels(kind core.AgentKind) {
	kind = agent.NormalizeKind(kind)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.spawnLocked(func() { c.publishModels(kind) })
}

func (c *Controller) publishModels(kind core.AgentKind) {
	models, err := c.modelsFor(c.base, kind)
	if c.base.Err() != nil {
		return // shutdown cancelled the request; no stale answer after it
	}
	list := core.ModelList{Agent: kind, Models: models}
	if err != nil {
		list.Models = nil
		list.Err = modelErrText(kind, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.base.Err() != nil {
		return
	}
	c.emitLocked(core.Event{Kind: core.EvModels, Models: &list})
}

// modelsFor reads the model list of kind, using the short-lived success cache and sharing one
// in-flight query per agent. The query belongs to the controller, not to any one caller: a
// caller cancellation stops its wait without breaking the result for concurrent callers, and
// Close still cancels the query itself through base.
func (c *Controller) modelsFor(ctx context.Context, kind core.AgentKind) ([]core.ModelInfo, error) {
	kind = agent.NormalizeKind(kind)
	if !knownModelAgent(kind) {
		return nil, unknownModelAgentError{kind: kind}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := c.base.Err(); err != nil {
		return nil, err
	}
	if c.deps.ListModels == nil {
		return nil, errModelListingUnavailable
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.base.Err(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if ent, ok := c.modelCache[kind]; ok && c.now().Before(ent.at.Add(modelCacheTTL)) {
		models := slices.Clone(ent.models)
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
		if err := c.base.Err(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
		c.mu.Unlock()
		return models, nil
	}
	f := c.modelFetches[kind]
	if f == nil {
		f = c.startModelFetchLocked(kind)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.base.Err(); err != nil {
			return nil, err
		}
		if f.err != nil {
			return nil, f.err
		}
		return slices.Clone(f.models), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.base.Done():
		return nil, c.base.Err()
	}
}

// startModelFetchLocked starts the only in-flight query for kind. The query itself runs off
// the controller lock and is tracked as controller work, so Close waits for a cooperative
// implementation after base cancellation.
func (c *Controller) startModelFetchLocked(kind core.AgentKind) *modelFetch {
	f := &modelFetch{done: make(chan struct{})}
	c.modelFetches[kind] = f
	listModels := c.deps.ListModels
	base := c.base
	if !c.spawnLocked(func() {
		models, err := listModels(base, kind)
		c.mu.Lock()
		if err == nil {
			f.models = slices.Clone(models)
			if !c.closed && base.Err() == nil {
				c.modelCache[kind] = modelCacheEntry{at: c.now(), models: slices.Clone(models)}
			}
		} else {
			f.err = err
		}
		if c.modelFetches[kind] == f {
			delete(c.modelFetches, kind)
		}
		close(f.done)
		c.mu.Unlock()
	}) {
		delete(c.modelFetches, kind)
		f.err = ErrClosed
		close(f.done)
	}
	return f
}

// modelErrText makes the answer safe to draw: one line, bounded, and without control
// characters. Errors from catalog implementations are already user-facing; this only keeps a
// malformed or verbose one from breaking the UI.
func modelErrText(kind core.AgentKind, err error) string {
	if err == nil {
		return ""
	}
	var unknown unknownModelAgentError
	switch {
	case errors.As(err, &unknown):
		return fmt.Sprintf("Unknown agent %q", shorten(agent.SanitizeDiag(string(unknown.kind)), 40))
	case errors.Is(err, errModelListingUnavailable):
		return "Listing models isn't available"
	case errors.Is(err, context.Canceled):
		return "Reading the model list was cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("Reading %s's models took too long", agentDisplayName(kind))
	}
	if detail := shorten(agent.SanitizeDiag(err.Error()), modelErrorRunes); detail != "" {
		return fmt.Sprintf("Couldn't read %s's models: %s", agentDisplayName(kind), detail)
	}
	return fmt.Sprintf("Couldn't read %s's models", agentDisplayName(kind))
}
