package copybook_test

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

func TestStepN(t *testing.T) {
	for n, want := range map[int]string{1: "Step 1", 3: "Step 3", 12: "Step 12"} {
		if got := copybook.StepN(n); got != want {
			t.Errorf("StepN(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestSteps(t *testing.T) {
	for n, want := range map[int]string{
		0: "0 steps", 1: "1 step", 2: "2 steps", 27: "27 steps", -1: "-1 steps",
	} {
		if got := copybook.Steps(n); got != want {
			t.Errorf("Steps(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestTextNeverBlank proves Text cannot return "" for an unknown key: a Key's value is the
// copy itself, so even an undeclared key renders its own text instead of a silent blank.
func TestTextNeverBlank(t *testing.T) {
	if got := copybook.Text("not a declared key"); got == "" {
		t.Error("Text returned an empty string")
	}
}
