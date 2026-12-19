// Package mcp implements the newline-delimited JSON-RPC (MCP) stdio server that
// Claude Code talks to (`fazai mcp`), plus the tool types shared with the daemon
// over IPC.
package mcp

import "encoding/json"

// Tool describes one MCP tool, as returned by tools/list.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// CallParams are the parameters of a tools/call request. Session and RequestID
// are fazai-private fields the stdio proxy adds toward the daemon; they never
// come from model arguments.
type CallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Session   string          `json:"session,omitempty"`
	RequestID string          `json:"requestId,omitempty"`
}

// CancelParams are the parameters of the private tools.cancel request the
// proxy sends when a tool call's context is canceled.
type CancelParams struct {
	Session   string `json:"session,omitempty"`
	RequestID string `json:"requestId"`
}

// CallResult is the result of a tools/call request.
type CallResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Content is one result block: text, or base64 media such as an image.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}
