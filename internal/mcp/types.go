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

// CallParams are the parameters of a tools/call request. Session is a
// fazai-private capability the stdio proxy adds toward the daemon; it never
// comes from model arguments.
type CallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Session   string          `json:"session,omitempty"`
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
