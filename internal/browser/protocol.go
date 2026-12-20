package browser

import "encoding/json"

// ProtocolVersion is the only browser transport version this daemon speaks.
const ProtocolVersion = 1

const (
	messageTypeHello  = "hello"
	messageTypeReady  = "ready"
	messageTypeCall   = "call"
	messageTypeCancel = "cancel"
	messageTypeReply  = "reply"
)

// AttachParams starts one browser host session.
type AttachParams struct {
	Version int `json:"version"`
}

// AttachResult returns the opaque capability token for this session.
type AttachResult struct {
	Token string `json:"token"`
}

// PollParams waits for the next native message for a session.
type PollParams struct {
	Token string `json:"token"`
}

// PollResult carries at most one native message. An empty result means the bounded poll expired.
type PollResult struct {
	Message *Message `json:"message,omitempty"`
}

// ReplyParams completes one delivered command. Exactly one of Result and Error is set.
type ReplyParams struct {
	Token  string          `json:"token"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// DetachParams ends one browser host session.
type DetachParams struct {
	Token string `json:"token"`
}

// StatusResult is empty when the extension is connected and otherwise explains why it is not.
type StatusResult struct {
	Status string `json:"status"`
}

// Message is a daemon-to-extension native messaging envelope. Method, Args and DeadlineMS are
// present for calls; cancel envelopes carry only Type and ID. Version is used by hello and ready.
type Message struct {
	Type       string          `json:"type"`
	ID         string          `json:"id,omitempty"`
	Method     string          `json:"method,omitempty"`
	Args       json.RawMessage `json:"args,omitempty"`
	DeadlineMS int64           `json:"deadline_ms,omitempty"`
	Version    int             `json:"version,omitempty"`
}

var browserMethods = map[string]struct{}{
	"tabs":       {},
	"activate":   {},
	"open":       {},
	"close":      {},
	"navigate":   {},
	"snapshot":   {},
	"click":      {},
	"fill":       {},
	"select":     {},
	"press":      {},
	"scroll":     {},
	"text":       {},
	"screenshot": {},
	"wait":       {},
}

var mutatingBrowserMethods = map[string]struct{}{
	"activate": {},
	"open":     {},
	"close":    {},
	"navigate": {},
	"click":    {},
	"fill":     {},
	"select":   {},
	"press":    {},
	"scroll":   {},
}
