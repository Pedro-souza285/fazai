package agent

import (
	"errors"
	"strings"
	"testing"
)

func TestVerifiedModelUnavailable(t *testing.T) {
	diagnostic := "There's an issue with the selected model (stale-model). It may not exist or you may not have access to it."
	for name, tc := range map[string]struct {
		requested string
		terminal  string
		machine   bool
		want      bool
	}{
		"machine marker":             {"stale-model", "terminal error text", true, true},
		"unrelated terminal error":   {"stale-model", "endpoint not found", false, false},
		"exact diagnostic":           {"stale-model", diagnostic, false, true},
		"unverified -- hint suffix":  {"stale-model", diagnostic + " Run --model to pick a different model.", false, false},
		"unverified / hint suffix":   {"stale-model", diagnostic + " Run /model to pick a different model.", false, false},
		"diagnostic plus other text": {"stale-model", diagnostic + " Try again later.", false, false},
		"diagnostic for other model": {"stale-model", strings.Replace(diagnostic, "stale-model", "fallback-model", 1), true, false},
		"arbitrary text":             {"stale-model", "the model looked unavailable in arbitrary assistant text", false, false},
		"similar diagnostic":         {"stale-model", "There is an issue with the selected model (stale-model).", false, false},
		"empty requested":            {"", diagnostic, true, false},
	} {
		if got := verifiedModelUnavailable(tc.requested, tc.terminal, tc.machine); got != tc.want {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}

func TestIsModelNotFoundAssistantRequiresMachineShape(t *testing.T) {
	var top assistantMsg
	top.Error = modelNotFoundMarker
	top.IsAPIErrorMessage = true
	if !isModelNotFoundAssistant(&top) {
		t.Fatal("top-level machine envelope not recognized")
	}
	var nested assistantMsg
	nested.Message.Error = modelNotFoundMarker
	nested.IsAPIErrorMessage = true
	if !isModelNotFoundAssistant(&nested) {
		t.Fatal("nested machine envelope not recognized")
	}
	top.IsAPIErrorMessage = false
	if isModelNotFoundAssistant(&top) {
		t.Fatal("model_not_found without is_api_error_message is not positive evidence")
	}
	nested.IsAPIErrorMessage = true
	nested.Message.Error = "rate_limit"
	if isModelNotFoundAssistant(&nested) {
		t.Fatal("unrelated API error recognized as a stale model")
	}
}

func TestModelUnavailableErrorPreservesUnderlyingText(t *testing.T) {
	turn := &TurnError{Subtype: "success", Message: "exact terminal diagnostic"}
	err := error(&ModelUnavailableError{Model: "stale-model", Err: turn})
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatal("does not match ErrModelUnavailable")
	}
	var asTurn *TurnError
	if !errors.As(err, &asTurn) || asTurn != turn {
		t.Fatalf("does not unwrap to the turn error")
	}
	if err.Error() != turn.Error() {
		t.Fatalf("error text %q, want ordinary Claude error byte-for-byte %q", err.Error(), turn.Error())
	}
}
