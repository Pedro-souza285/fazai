package mcp

import "encoding/json"

// JSON-RPC 2.0 wire shapes. MCP over stdio is one message per line.
const jsonrpcVersion = "2.0"

// JSON-RPC 2.0 error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603

	// codeNotInitialized rejects tool requests before the initialized
	// notification (the LSP convention MCP clients also use).
	codeNotInitialized = -32002

	// codeServerBusy rejects a request when too many are already in flight.
	codeServerBusy = -32000
)

// request is one inbound JSON-RPC message. ID stays raw so string and number
// ids echo back byte-for-byte; a missing ID means notification.
type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// response is one outbound reply; exactly one of Result/Error is set.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// serverInfo answers initialize.
type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// capabilities reports what this server speaks; only tools.
type capabilities struct {
	Tools struct{} `json:"tools"`
}

type initializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    capabilities `json:"capabilities"`
	ServerInfo      serverInfo   `json:"serverInfo"`
}

// listResult is the result object of tools/list.
type listResult struct {
	Tools []Tool `json:"tools"`
}
