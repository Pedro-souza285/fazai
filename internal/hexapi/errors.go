// Package hexapi talks to Hex's local HTTP API for live voice dictation.
package hexapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"unicode/utf8"
)

var (
	// ErrNotRunning indicates that Hex isn't running or its local API isn't reachable.
	ErrNotRunning = errors.New("Hex isn't running")
	// ErrInvalidDiscovery indicates that Hex's local-api.json exists but is malformed.
	ErrInvalidDiscovery = errors.New("Hex discovery file is invalid")
	// ErrBusy indicates that Hex already has an active dictation (e.g. the user's hotkey).
	ErrBusy = errors.New("Hex is already recording")
	// ErrUnauthorized indicates that Hex rejected the bearer or dictation ownership token.
	ErrUnauthorized = errors.New("Hex rejected authentication")
	// ErrNotFound indicates that the dictation was not found or its lease expired.
	ErrNotFound = errors.New("Hex dictation not found")
	// ErrCanceled indicates that the dictation was canceled before finishing.
	ErrCanceled = errors.New("Hex dictation canceled")
)

const maxErrorDetailLen = 256

// APIError describes a non-2xx HTTP response from Hex's local API.
// Tokens are never included in its fields or formatted output.
type APIError struct {
	Op         string
	StatusCode int
	Code       string
	Message    string
	Err        error
}

// Error returns a plain sentence-case description suitable for logs and UI notices.
func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		if e.Message != "" && !strings.EqualFold(e.Message, e.Err.Error()) {
			return fmt.Sprintf("%s: %s (HTTP %d: %s)", e.Op, e.Err.Error(), e.StatusCode, e.Message)
		}
		return fmt.Sprintf("%s: %s (HTTP %d)", e.Op, e.Err.Error(), e.StatusCode)
	}
	detail := e.Message
	if detail == "" {
		detail = e.Code
	}
	if detail != "" {
		return fmt.Sprintf("%s: Hex returned HTTP %d: %s", e.Op, e.StatusCode, detail)
	}
	return fmt.Sprintf("%s: Hex returned HTTP %d", e.Op, e.StatusCode)
}

// Unwrap returns the classified sentinel error, if any.
func (e *APIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsBusy reports whether err indicates Hex already has an active dictation.
func IsBusy(err error) bool {
	return errors.Is(err, ErrBusy)
}

// IsNotRunning reports whether err indicates Hex is absent or unreachable.
func IsNotRunning(err error) bool {
	return errors.Is(err, ErrNotRunning)
}

func classifyHTTPError(op string, statusCode int, body []byte, secrets ...string) error {
	code, msg := parseErrorBody(body)
	rawLower := strings.ToLower(string(body))

	// Hex's actual 409 codes (dictation/service.rs): dictation-busy on start,
	// dictation-not-active for a dead or foreign lease, cancelled for a finish that lost to a
	// cancel, dictation-finishing for a cancel while finishing. Only the first is "busy";
	// dictation-finishing keeps its code and gets no sentinel so nothing treats it as a stale
	// lease or a second recording.
	codeLower := strings.ToLower(strings.TrimSpace(code))
	var sentinel error
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		sentinel = ErrUnauthorized
	case codeLower == "dictation-not-active" || codeLower == "dictation-not-found":
		sentinel = ErrNotFound
	case codeLower == "cancelled":
		sentinel = ErrCanceled
	case codeLower == "dictation-finishing":
		sentinel = nil
	case containsBusyMarker(code) || containsBusyMarker(msg) || containsBusyMarker(rawLower):
		sentinel = ErrBusy
	case statusCode == http.StatusNotFound && codeLower != "service-capture-unavailable":
		sentinel = ErrNotFound
	}

	if msg == "" && code == "" {
		msg = sanitizeDetail(string(body), secrets...)
	} else {
		code = sanitizeDetail(code, secrets...)
		msg = sanitizeDetail(msg, secrets...)
	}

	return &APIError{
		Op:         op,
		StatusCode: statusCode,
		Code:       code,
		Message:    msg,
		Err:        sentinel,
	}
}

func containsBusyMarker(s string) bool {
	return strings.Contains(strings.ToLower(s), "dictation-busy")
}

func parseErrorBody(body []byte) (code, message string) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || trimmed[0] != '{' {
		return "", ""
	}
	var env struct {
		Error   json.RawMessage `json:"error"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", ""
	}
	code = env.Code
	message = env.Message
	if len(env.Error) > 0 {
		var errStr string
		if err := json.Unmarshal(env.Error, &errStr); err == nil {
			if code == "" {
				code = errStr
			} else if message == "" {
				message = errStr
			}
		} else {
			var errObj struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(env.Error, &errObj); err == nil {
				if code == "" {
					code = errObj.Code
				}
				if message == "" {
					message = errObj.Message
				}
			}
		}
	}
	return code, message
}

func sanitizeDetail(s string, secrets ...string) string {
	s = redactTokens(s, secrets...)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxErrorDetailLen {
		end := maxErrorDetailLen
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end] + "…"
	}
	return s
}

func redactTokens(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	return s
}

func isDialError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	return false
}
