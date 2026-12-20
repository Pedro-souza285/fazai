package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

const (
	ipcAttachMethod  = "browser.attach"
	ipcPollMethod    = "browser.poll"
	ipcReplyMethod   = "browser.reply"
	ipcDetachMethod  = "browser.detach"
	ipcStatusMethod  = "browser.status"
	smallParamsLimit = 1024
)

// Register exposes the bridge on the daemon IPC server. The host may use only these five methods.
func (b *Bridge) Register(srv *ipc.Server) {
	srv.Handle(ipcAttachMethod, b.handleAttach)
	srv.Handle(ipcPollMethod, b.handlePoll)
	srv.Handle(ipcReplyMethod, b.handleReply)
	srv.Handle(ipcDetachMethod, b.handleDetach)
	srv.Handle(ipcStatusMethod, b.handleStatus)
}

func (b *Bridge) handleAttach(_ context.Context, raw json.RawMessage) (any, error) {
	var params AttachParams
	if err := decodeParams(raw, smallParamsLimit, &params); err != nil {
		return nil, err
	}
	if params.Version != ProtocolVersion {
		return nil, fmt.Errorf("unsupported browser protocol version %d", params.Version)
	}
	token, err := b.attach()
	if err != nil {
		return nil, err
	}
	return AttachResult{Token: token}, nil
}

func (b *Bridge) handlePoll(_ context.Context, raw json.RawMessage) (any, error) {
	var params PollParams
	if err := decodeParams(raw, smallParamsLimit, &params); err != nil {
		return nil, err
	}
	if err := validateTokenShape(params.Token); err != nil {
		return nil, err
	}
	message, err := b.poll(params.Token)
	if err != nil {
		return nil, err
	}
	return PollResult{Message: message}, nil
}

func (b *Bridge) handleReply(_ context.Context, raw json.RawMessage) (any, error) {
	var params ReplyParams
	if err := decodeParams(raw, maxReplyBytes+smallParamsLimit, &params); err != nil {
		return nil, err
	}
	if err := validateReply(params); err != nil {
		return nil, err
	}
	if err := b.reply(params); err != nil {
		return nil, err
	}
	return nil, nil
}

func (b *Bridge) handleDetach(_ context.Context, raw json.RawMessage) (any, error) {
	var params DetachParams
	if err := decodeParams(raw, smallParamsLimit, &params); err != nil {
		return nil, err
	}
	if err := validateTokenShape(params.Token); err != nil {
		return nil, err
	}
	if err := b.detach(params.Token); err != nil {
		return nil, err
	}
	return nil, nil
}

func (b *Bridge) handleStatus(_ context.Context, raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("{}")) && !bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("browser.status takes no parameters")
	}
	return StatusResult{Status: b.Status()}, nil
}

func decodeParams(raw json.RawMessage, limit int, out any) error {
	if len(raw) == 0 {
		return errors.New("missing browser IPC parameters")
	}
	if len(raw) > limit {
		return errors.New("browser IPC parameters are too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid browser IPC parameters: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("invalid browser IPC parameters: trailing data")
	}
	return nil
}

func validateTokenShape(token string) error {
	if token == "" {
		return errors.New("missing browser session token")
	}
	if len(token) > maxTokenLen || !utf8.ValidString(token) {
		return errors.New("invalid browser session token")
	}
	return nil
}

func validateReply(reply ReplyParams) error {
	if err := validateTokenShape(reply.Token); err != nil {
		return err
	}
	if reply.ID == "" {
		return errors.New("missing browser command id")
	}
	if len(reply.ID) > maxCommandIDLen || !utf8.ValidString(reply.ID) {
		return errors.New("invalid browser command id")
	}
	if (len(reply.Result) != 0) == (reply.Error != "") {
		return errors.New("browser reply must contain exactly one of result or error")
	}
	if len(reply.Result) != 0 {
		if len(reply.Result) > maxReplyBytes {
			return errors.New("browser reply is too large")
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(reply.Result, &object); err != nil || object == nil {
			return errors.New("browser reply result must be a JSON object")
		}
		return nil
	}
	if len(reply.Error) > maxErrorLen || !utf8.ValidString(reply.Error) || !printableSingleLine(reply.Error) {
		return errors.New("invalid browser error text")
	}
	return nil
}

func printableSingleLine(text string) bool {
	for _, r := range text {
		if r != ' ' && (r < 0x20 || r == 0x7f) {
			return false
		}
	}
	return true
}
