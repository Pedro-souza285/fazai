package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
)

func TestBuildCoreWiresListModelsDependency(t *testing.T) {
	calls := make(chan core.AgentKind, 1)
	deps := coreDeps{
		Settings: core.DefaultSettings(),
		Screen:   &fakedesk.Screen{},
		Input:    &fakedesk.Input{},
		Windows:  fakedesk.NewWindows(),
		Voice: func(context.Context, string) (orchestrator.Dictation, error) {
			return nil, errors.New("voice unavailable")
		},
		NewAgent: func(context.Context, agent.Options) (orchestrator.AgentSession, error) {
			return nil, errors.New("agent unavailable")
		},
		Watcher: newFakeWatcher(),
		ListModels: func(_ context.Context, kind core.AgentKind) ([]core.ModelInfo, error) {
			calls <- kind
			return []core.ModelInfo{{ID: "vision-model"}}, nil
		},
	}
	c, err := buildCore(context.Background(), deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("core.Close: %v", err)
		}
	})

	c.ctl.ListModels(core.AgentClaude)
	select {
	case kind := <-calls:
		if kind != core.AgentClaude {
			t.Fatalf("ListModels kind %q, want %q", kind, core.AgentClaude)
		}
	case <-time.After(waitFor):
		t.Fatal("wired ListModels dependency was not called")
	}
}
