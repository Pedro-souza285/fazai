package browser

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

func framingTestRawFrame(body []byte) []byte {
	frame := make([]byte, 4+len(body))
	binary.NativeEndian.PutUint32(frame[:4], uint32(len(body)))
	copy(frame[4:], body)
	return frame
}

type framingTestChunkReader struct {
	data  []byte
	chunk int
	reads int
}

func (r *framingTestChunkReader) Read(p []byte) (int, error) {
	r.reads++
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.chunk
	if n <= 0 || n > len(p) {
		n = len(p)
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

type framingTestChunkWriter struct {
	buf   bytes.Buffer
	chunk int
}

func (w *framingTestChunkWriter) Write(p []byte) (int, error) {
	n := w.chunk
	if n <= 0 || n > len(p) {
		n = len(p)
	}
	w.buf.Write(p[:n])
	return n, nil
}

type framingTestFailWriter struct {
	buf   bytes.Buffer
	limit int
	err   error
}

func (w *framingTestFailWriter) Write(p []byte) (int, error) {
	if w.buf.Len() >= w.limit {
		return 0, w.err
	}
	n := len(p)
	if rem := w.limit - w.buf.Len(); n > rem {
		n = rem
	}
	w.buf.Write(p[:n])
	if n < len(p) {
		return n, w.err
	}
	return n, nil
}

type framingTestZeroWriter struct{}

func (framingTestZeroWriter) Write([]byte) (int, error) { return 0, nil }

type framingTestErrReader struct{ err error }

func (r framingTestErrReader) Read([]byte) (int, error) { return 0, r.err }

func TestFramingWriteExactBytes(t *testing.T) {
	var out bytes.Buffer
	msg := Message{Type: messageTypeCall, ID: "id-1", Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: 5000}
	if err := writeNativeFrame(&out, msg, maxNativeOutbound); err != nil {
		t.Fatalf("writeNativeFrame: %v", err)
	}
	body := []byte(`{"type":"call","id":"id-1","method":"tabs","args":{},"deadline_ms":5000}`)
	want := make([]byte, 4+len(body))
	binary.NativeEndian.PutUint32(want[:4], uint32(len(body)))
	copy(want[4:], body)
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("frame bytes = %x, want %x", out.Bytes(), want)
	}
	if got := binary.NativeEndian.Uint32(out.Bytes()[:4]); int(got) != len(body) {
		t.Fatalf("header length = %d, want %d", got, len(body))
	}
}

func TestFramingReadAndWriteRoundtrip(t *testing.T) {
	messages := []any{
		map[string]any{"type": "hello", "version": 1},
		map[string]any{"type": "reply", "id": "é-東京-🚀", "result": map[string]any{"text": "olá, 世界 👋"}},
	}
	var wire bytes.Buffer
	for _, msg := range messages {
		if err := writeNativeFrame(&wire, msg, maxNativeOutbound); err != nil {
			t.Fatalf("writeNativeFrame: %v", err)
		}
	}

	for i, msg := range messages {
		raw, err := readNativeFrame(&wire, maxNativeInbound)
		if err != nil {
			t.Fatalf("readNativeFrame frame %d: %v", i, err)
		}
		want, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal want %d: %v", i, err)
		}
		if !bytes.Equal(raw, want) {
			t.Fatalf("frame %d = %s, want %s", i, raw, want)
		}
	}
	if _, err := readNativeFrame(&wire, maxNativeInbound); err != io.EOF {
		t.Fatalf("EOF after last frame = %v, want io.EOF", err)
	}
}

func TestFramingReadTwoFramesFromShortReads(t *testing.T) {
	wire := append(
		framingTestRawFrame([]byte(`{"n":1}`)),
		framingTestRawFrame([]byte(`{"n":2,"text":"ação"}`))...,
	)
	for _, chunk := range []int{1, 2, 3, 5} {
		reader := &framingTestChunkReader{data: append([]byte(nil), wire...), chunk: chunk}
		first, err := readNativeFrame(reader, maxNativeInbound)
		if err != nil {
			t.Fatalf("chunk %d first frame: %v", chunk, err)
		}
		if string(first) != `{"n":1}` {
			t.Fatalf("chunk %d first frame = %s", chunk, first)
		}
		second, err := readNativeFrame(reader, maxNativeInbound)
		if err != nil {
			t.Fatalf("chunk %d second frame: %v", chunk, err)
		}
		if string(second) != `{"n":2,"text":"ação"}` {
			t.Fatalf("chunk %d second frame = %s", chunk, second)
		}
		if _, err := readNativeFrame(reader, maxNativeInbound); err != io.EOF {
			t.Fatalf("chunk %d final EOF = %v, want io.EOF", chunk, err)
		}
	}
}

func TestFramingReadEmptyStreamIsCleanEOF(t *testing.T) {
	raw, err := readNativeFrame(bytes.NewReader(nil), maxNativeInbound)
	if err != io.EOF {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	if raw != nil {
		t.Fatalf("frame = %s, want nil", raw)
	}
}

func TestFramingReadShortHeader(t *testing.T) {
	full := framingTestRawFrame([]byte(`{"ok":true}`))
	for n := 1; n < 4; n++ {
		_, err := readNativeFrame(bytes.NewReader(full[:n]), maxNativeInbound)
		if err == nil {
			t.Fatalf("short header %d bytes: got nil error", n)
		}
		if errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short header %d bytes reported clean EOF: %v", n, err)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short header %d bytes err = %v, want ErrUnexpectedEOF", n, err)
		}
	}
}

func TestFramingReadShortBody(t *testing.T) {
	full := framingTestRawFrame([]byte(`{"ok":true}`))
	for n := 0; n < len(full)-4; n++ {
		data := append([]byte(nil), full[:4+n]...)
		_, err := readNativeFrame(bytes.NewReader(data), maxNativeInbound)
		if err == nil {
			t.Fatalf("short body %d bytes: got nil error", n)
		}
		if errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short body %d bytes reported clean EOF: %v", n, err)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short body %d bytes err = %v, want ErrUnexpectedEOF", n, err)
		}
	}
}

func TestFramingReadTruncatedSecondFrame(t *testing.T) {
	first := framingTestRawFrame([]byte(`{"ok":true}`))
	second := framingTestRawFrame([]byte(`{"second":true}`))
	for cut := 1; cut < 4; cut++ {
		data := append(append([]byte(nil), first...), second[:cut]...)
		r := bytes.NewReader(data)
		if _, err := readNativeFrame(r, maxNativeInbound); err != nil {
			t.Fatalf("first frame: %v", err)
		}
		if _, err := readNativeFrame(r, maxNativeInbound); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated second header cut %d err = %v, want ErrUnexpectedEOF", cut, err)
		}
	}
	data := append(append([]byte(nil), first...), second[:len(second)-1]...)
	r := bytes.NewReader(data)
	if _, err := readNativeFrame(r, maxNativeInbound); err != nil {
		t.Fatalf("first frame: %v", err)
	}
	if _, err := readNativeFrame(r, maxNativeInbound); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated second body err = %v, want ErrUnexpectedEOF", err)
	}
}

func TestFramingReadZeroLengthRejected(t *testing.T) {
	_, err := readNativeFrame(bytes.NewReader([]byte{0, 0, 0, 0}), maxNativeInbound)
	if err == nil {
		t.Fatal("zero length frame: got nil error")
	}
	if errors.Is(err, io.EOF) {
		t.Fatalf("zero length frame returned EOF: %v", err)
	}
}

func TestFramingReadBoundsBeforeReadingBody(t *testing.T) {
	cases := []struct {
		name  string
		limit int
		size  uint32
	}{
		{"above inbound limit", maxNativeInbound, maxNativeInbound + 1},
		{"above uint32 top", maxNativeInbound, math.MaxUint32},
		{"negative limit", -1, 1},
		{"zero limit", 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var header [4]byte
			binary.NativeEndian.PutUint32(header[:], tc.size)
			// Only the header is available; reading the body would return a short-body error instead.
			reader := &framingTestChunkReader{data: header[:], chunk: 4}
			_, err := readNativeFrame(reader, tc.limit)
			if err == nil {
				t.Fatal("got nil error")
			}
			if !strings.Contains(err.Error(), "exceeds limit") {
				t.Fatalf("err = %v, want length limit error", err)
			}
			if reader.reads != 1 {
				t.Fatalf("reader called %d times, want 1 header read only", reader.reads)
			}
			if len(reader.data) != 0 {
				t.Fatalf("unread header bytes remain: %d", len(reader.data))
			}
		})
	}
}

func TestFramingReadLimitBoundary(t *testing.T) {
	body := []byte(`{"a":1}`)
	frame := framingTestRawFrame(body)
	if _, err := readNativeFrame(bytes.NewReader(frame), len(body)); err != nil {
		t.Fatalf("frame at exact limit: %v", err)
	}
	if _, err := readNativeFrame(bytes.NewReader(frame), len(body)-1); err == nil {
		t.Fatal("frame over limit: got nil error")
	}
}

func TestFramingReadUTF8AndJSONValidation(t *testing.T) {
	invalid := []struct {
		name string
		body []byte
		want string
	}{
		{"scalar number", []byte(`123`), "JSON object"},
		{"scalar string", []byte(`"hello"`), "JSON object"},
		{"true", []byte(`true`), "JSON object"},
		{"array", []byte(`[{"a":1}]`), "JSON object"},
		{"null", []byte(`null`), "JSON object"},
		{"object trailing object", []byte(`{"a":1}{"b":2}`), "JSON"},
		{"object trailing scalar", []byte(`{"a":1} 2`), "JSON"},
		{"object trailing garbage", []byte(`{"a":1}x`), "JSON"},
		{"unterminated object", []byte(`{"a":`), "JSON"},
		{"whitespace only", []byte(" \n\t "), "JSON object"},
		{"leading comment", []byte(`/*x*/{"a":1}`), "JSON object"},
		{"leading NBSP", []byte("\u00a0{\"a\":1}"), "JSON object"},
		{"trailing NBSP", []byte("{\"a\":1}\u00a0"), "JSON"},
		{"leading vertical tab", []byte("\v{\"a\":1}"), "JSON object"},
		{"trailing vertical tab", []byte("{\"a\":1}\v"), "JSON"},
		{"invalid utf8", []byte{'{', '"', 'a', '"', ':', '"', 0xff, '"', '}'}, "UTF-8"},
		{"invalid utf8 scalar", []byte{0xff}, "UTF-8"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readNativeFrame(bytes.NewReader(framingTestRawFrame(tc.body)), maxNativeInbound)
			if err == nil {
				t.Fatal("got nil error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
			if errors.Is(err, io.EOF) {
				t.Fatalf("invalid frame returned EOF: %v", err)
			}
		})
	}

	valid := [][]byte{
		[]byte(`{}`),
		[]byte(" \t\r\n{\"a\":1}\n\t "),
		[]byte(`{"text":"olá 東京 🚀"}`),
		[]byte(`{"nested":{"x":[true,null,1.5]}}`),
	}
	for _, body := range valid {
		raw, err := readNativeFrame(bytes.NewReader(framingTestRawFrame(body)), maxNativeInbound)
		if err != nil {
			t.Fatalf("valid body %q: %v", body, err)
		}
		if !bytes.Equal(raw, body) {
			t.Fatalf("raw = %q, want %q", raw, body)
		}
	}
}

func TestFramingReadPropagatesReaderErrors(t *testing.T) {
	sentinel := errors.New("boom")
	if _, err := readNativeFrame(framingTestErrReader{err: sentinel}, maxNativeInbound); !errors.Is(err, sentinel) {
		t.Fatalf("header reader error = %v, want %v", err, sentinel)
	}

	header := make([]byte, 4)
	binary.NativeEndian.PutUint32(header, 5)
	reader := io.MultiReader(bytes.NewReader(header), framingTestErrReader{err: sentinel})
	if _, err := readNativeFrame(reader, maxNativeInbound); !errors.Is(err, sentinel) {
		t.Fatalf("body reader error = %v, want %v", err, sentinel)
	}
}

func TestFramingWriteChunkedAndShortWriters(t *testing.T) {
	msg := map[string]any{"type": "ready", "version": 1, "text": "ação"}
	var want bytes.Buffer
	if err := writeNativeFrame(&want, msg, maxNativeOutbound); err != nil {
		t.Fatalf("reference write: %v", err)
	}

	for _, chunk := range []int{1, 2, 3, 4, 5, 7} {
		w := &framingTestChunkWriter{chunk: chunk}
		if err := writeNativeFrame(w, msg, maxNativeOutbound); err != nil {
			t.Fatalf("chunk %d write: %v", chunk, err)
		}
		if !bytes.Equal(w.buf.Bytes(), want.Bytes()) {
			t.Fatalf("chunk %d bytes differ: got %x want %x", chunk, w.buf.Bytes(), want.Bytes())
		}
	}

	if err := writeNativeFrame(framingTestZeroWriter{}, msg, maxNativeOutbound); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("zero writer err = %v, want io.ErrShortWrite", err)
	}

	sentinel := errors.New("disk full")
	for _, cut := range []int{0, 1, 2, 3, 4, 5, want.Len() - 1} {
		fw := &framingTestFailWriter{limit: cut, err: sentinel}
		err := writeNativeFrame(fw, msg, maxNativeOutbound)
		if !errors.Is(err, sentinel) {
			t.Fatalf("failing writer cut %d err = %v, want %v", cut, err, sentinel)
		}
	}
}

func TestFramingWriteBoundsAndObjectValidation(t *testing.T) {
	msg := map[string]any{"type": "ready", "version": 1}
	var reference bytes.Buffer
	if err := writeNativeFrame(&reference, msg, maxNativeOutbound); err != nil {
		t.Fatalf("reference write: %v", err)
	}
	payloadLen := reference.Len() - 4

	for _, limit := range []int{payloadLen, payloadLen + 1, maxNativeOutbound} {
		var out bytes.Buffer
		if err := writeNativeFrame(&out, msg, limit); err != nil {
			t.Fatalf("limit %d exact/above: %v", limit, err)
		}
		if !bytes.Equal(out.Bytes(), reference.Bytes()) {
			t.Fatalf("limit %d bytes differ", limit)
		}
	}
	for _, limit := range []int{payloadLen - 1, 0, -1} {
		var out bytes.Buffer
		if err := writeNativeFrame(&out, msg, limit); err == nil {
			t.Fatalf("limit %d: got nil error", limit)
		}
		if out.Len() != 0 {
			t.Fatalf("limit %d wrote %d bytes on error", limit, out.Len())
		}
	}

	invalid := []any{
		nil,
		"hello",
		42,
		[]int{1, 2},
		map[string]any{"bad": func() {}},
	}
	for _, value := range invalid {
		var out bytes.Buffer
		if err := writeNativeFrame(&out, value, maxNativeOutbound); err == nil {
			t.Fatalf("invalid message %#v: got nil error", value)
		}
		if out.Len() != 0 {
			t.Fatalf("invalid message %#v wrote %d bytes", value, out.Len())
		}
	}
}
