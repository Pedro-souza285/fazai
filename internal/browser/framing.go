package browser

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"unicode/utf8"
)

const (
	maxNativeInbound  = 8 << 20
	maxNativeOutbound = 1 << 20
)

// readNativeFrame reads one native messaging frame. A clean io.EOF is returned only when the
// stream ends exactly at a frame boundary; a truncated header or body returns a short-frame error.
func readNativeFrame(in io.Reader, limit int) (json.RawMessage, error) {
	header := make([]byte, 4)
	if _, err := io.ReadFull(in, header); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("native frame header: %w", io.ErrUnexpectedEOF)
		}
		return nil, fmt.Errorf("read native frame header: %w", err)
	}

	length := binary.NativeEndian.Uint32(header)
	if length == 0 {
		return nil, errors.New("native frame is empty")
	}
	if limit < 0 || uint64(length) > uint64(limit) {
		return nil, fmt.Errorf("native frame length %d exceeds limit %d", length, limit)
	}

	// The length is bounded above before allocating so a hostile header cannot force a large read.
	body := make([]byte, int(length))
	if _, err := io.ReadFull(in, body); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("native frame body: %w", io.ErrUnexpectedEOF)
		}
		return nil, fmt.Errorf("read native frame body: %w", err)
	}

	if !utf8.Valid(body) {
		return nil, errors.New("native frame is not valid UTF-8")
	}
	if err := validateJSONObject(body); err != nil {
		return nil, fmt.Errorf("native frame JSON: %w", err)
	}
	return json.RawMessage(body), nil
}

// writeNativeFrame encodes one JSON object as a single native messaging frame and writes it in
// full. It never writes logs or diagnostics to out.
func writeNativeFrame(out io.Writer, message any, limit int) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode native frame: %w", err)
	}
	if err := validateJSONObject(payload); err != nil {
		return fmt.Errorf("native frame JSON: %w", err)
	}
	if len(payload) == 0 || limit < 0 || len(payload) > limit {
		return fmt.Errorf("native frame length %d exceeds limit %d", len(payload), limit)
	}
	if uint64(len(payload)) > math.MaxUint32 {
		return fmt.Errorf("native frame length %d exceeds uint32", len(payload))
	}

	frame := make([]byte, 4+len(payload))
	binary.NativeEndian.PutUint32(frame[:4], uint32(len(payload)))
	copy(frame[4:], payload)
	if err := writeFull(out, frame); err != nil {
		return fmt.Errorf("write native frame: %w", err)
	}
	return nil
}

// validateJSONObject rejects scalars, arrays, null, invalid JSON and trailing data, accepting only
// one complete JSON object with optional JSON whitespace (space, tab, CR, LF) around it.
func validateJSONObject(data []byte) error {
	i := 0
	for i < len(data) && isJSONWhitespace(data[i]) {
		i++
	}
	if i == len(data) || data[i] != '{' {
		return errors.New("expected a single JSON object")
	}
	if json.Valid(data) {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	return errors.New("invalid JSON")
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func writeFull(out io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := out.Write(p)
		if n < 0 || n > len(p) {
			return errors.New("writer returned invalid byte count")
		}
		p = p[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
