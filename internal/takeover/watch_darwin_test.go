package takeover

import (
	"context"
	"errors"
	"testing"
)

func TestRunnerIsNeverHealthy(t *testing.T) {
	var got []Health
	err := New().Run(context.Background(), func(e Event) { t.Errorf("event %+v", e) }, func(h Health) { got = append(got, h) })
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if len(got) != 1 || got[0].OK() || got[0].Alive || got[0].Fault == "" {
		t.Fatalf("health = %+v, want one fault", got)
	}
}
