package tools

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWait(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "wait", `{"seconds":0.1}`)
	if p.Mutates || p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
		t.Fatalf("flags %+v", p)
	}
	if p.Step.Tool != "wait" || p.Step.Title != "Waiting 0.1 s" {
		t.Fatalf("step %+v", p.Step)
	}
	start := time.Now()
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 90*time.Millisecond || el > 3*time.Second {
		t.Fatalf("waited %s, want about 100ms", el)
	}
	if resText(t, res) != "Waited 0.1 s." {
		t.Fatalf("result %q", resText(t, res))
	}
}

func TestWaitBounds(t *testing.T) {
	c := newConvDeps(t)
	for _, a := range []string{
		`{"seconds":0}`, `{"seconds":0.05}`, `{"seconds":-1}`, `{"seconds":30.1}`, `{"seconds":3600}`,
		`{"seconds":"5"}`, `{}`, `{"seconds":1,"extra":1}`, `{"seconds":1e999}`,
	} {
		c.prepareErr(t, "wait", a)
	}
	c.prepare(t, "wait", `{"seconds":30}`)
	c.prepare(t, "wait", `{"seconds":0.1}`)
}

func TestWaitCancel(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "wait", `{"seconds":30}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a canceled wait kept waiting")
	}
}

func TestWaitDeadline(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "wait", `{"seconds":30}`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Run(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
}

func TestWaitPreCanceled(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "wait", `{"seconds":30}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := p.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("a pre-canceled wait waited")
	}
}
