package hexapi

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
)

const maxSSEEventBytes = 1 << 20 // 1 MiB per event/line

type sseEvent struct {
	Type string
	Data string
}

type sseReader struct {
	br         *bufio.Reader
	lastWasCR  bool
	checkedBOM bool
	lineBuf    []byte
	dataBuf    bytes.Buffer
	hasData    bool
	eventType  string
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{
		br:      bufio.NewReaderSize(r, 4096),
		lineBuf: make([]byte, 0, 256),
	}
}

// Next reads the next complete SSE event. It handles arbitrary read fragmentation,
// \n / \r\n / bare \r line endings, comment lines, and multi-line data fields.
func (s *sseReader) Next() (sseEvent, error) {
	for {
		line, eof, err := s.readLine()
		if err != nil {
			return sseEvent{}, err
		}
		if eof {
			// Clean EOF at an event boundary ends the stream normally; EOF mid-line
			// or with an unterminated event indicates a truncated stream.
			if len(line) > 0 || s.hasData || s.eventType != "" {
				return sseEvent{}, io.ErrUnexpectedEOF
			}
			return sseEvent{}, io.EOF
		}

		if len(line) == 0 {
			ev, ok := s.flushEvent()
			if ok {
				return ev, nil
			}
			continue
		}

		// Lines beginning with ':' are SSE comments / keepalives.
		if line[0] == ':' {
			continue
		}

		field, value := splitSSEField(line)
		switch field {
		case "event":
			s.eventType = value
		case "data":
			if s.hasData {
				if s.dataBuf.Len()+1 > maxSSEEventBytes {
					return sseEvent{}, errors.New("SSE event exceeds size limit")
				}
				s.dataBuf.WriteByte('\n')
			}
			if s.dataBuf.Len()+len(value) > maxSSEEventBytes {
				return sseEvent{}, errors.New("SSE event exceeds size limit")
			}
			s.dataBuf.WriteString(value)
			s.hasData = true
		case "id", "retry":
			// Valid SSE control fields; not needed for dictation streams.
		}
	}
}

func (s *sseReader) flushEvent() (sseEvent, bool) {
	evType := strings.TrimSpace(s.eventType)
	data := s.dataBuf.String()
	hasData := s.hasData

	s.eventType = ""
	s.dataBuf.Reset()
	s.hasData = false

	if !hasData && evType == "" {
		return sseEvent{}, false
	}
	return sseEvent{
		Type: evType,
		Data: data,
	}, true
}

// readLine reads one line terminated by \n, \r\n, or bare \r without lookahead blocking.
func (s *sseReader) readLine() ([]byte, bool, error) {
	s.lineBuf = s.lineBuf[:0]
	for {
		b, err := s.br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return s.finishLine(), true, nil
			}
			return nil, false, err
		}

		if b == '\n' {
			if s.lastWasCR {
				s.lastWasCR = false
				continue
			}
			return s.finishLine(), false, nil
		}

		s.lastWasCR = false
		if b == '\r' {
			s.lastWasCR = true
			return s.finishLine(), false, nil
		}

		if len(s.lineBuf) >= maxSSEEventBytes {
			return nil, false, fmt.Errorf("SSE line exceeds %d byte limit", maxSSEEventBytes)
		}
		s.lineBuf = append(s.lineBuf, b)
	}
}

func (s *sseReader) finishLine() []byte {
	line := s.lineBuf
	if !s.checkedBOM {
		s.checkedBOM = true
		line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
	}
	return line
}

func splitSSEField(line []byte) (field, value string) {
	idx := bytes.IndexByte(line, ':')
	if idx < 0 {
		return string(line), ""
	}
	field = string(line[:idx])
	rest := line[idx+1:]
	if len(rest) > 0 && rest[0] == ' ' {
		rest = rest[1:]
	}
	return field, string(rest)
}
