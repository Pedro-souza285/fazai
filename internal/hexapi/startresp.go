package hexapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

// maxStartScan bounds how much of a start response is walked for a lease. Hex's real answer
// is under 100 bytes; anything past this is not worth trusting for an identity.
const maxStartScan = 64 << 10

var errStartUndecodable = errors.New("Hex returned an undecodable response")

// startLease is the identity and metadata Hex returns from POST /dictations. Fields are set
// only when they appeared exactly once at the top level with the right type.
type startLease struct {
	id         string
	ownerToken string
	sampleRate int
}

// decodeStartResponse walks the top-level JSON object of a start response token by token.
//
// Hex 3.5.0 answers {"id":<u64 number>,"ownerToken":"hex_…","sampleRate":<u32>}. A lease may
// already exist on Hex even when the rest of the body is unusable (truncated, trailing
// garbage, wrong-typed sampleRate), so every identity field read before a failure is kept:
// the caller releases that lease rather than leaving Hex recording until the heartbeat
// expires. json.Unmarshal cannot do this because it validates the whole document first.
//
// The error never carries body text, so a malformed response cannot leak the owner token.
func decodeStartResponse(body []byte) (startLease, error) {
	// A body over the bound is malformed even if its prefix happens to parse; the identity is
	// still recovered from the prefix when it is unambiguous there.
	oversized := len(body) > maxStartScan
	if oversized {
		body = body[:maxStartScan]
	}
	var lease startLease
	dec := json.NewDecoder(bytes.NewReader(body))

	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return lease, errStartUndecodable
	}

	// seen counts top-level keys so a duplicated field is ambiguous and discarded.
	seen := map[string]int{}
	var idRaw, tokenRaw, rateRaw json.RawMessage
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			break
		}
		key, ok := keyTok.(string)
		if !ok {
			break
		}
		// Count the key before its value is read: a duplicated id or ownerToken whose second
		// value is truncated is still ambiguous, and must not leave the first one standing.
		seen[key]++
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			// Truncated or malformed value: nothing after it can be trusted.
			finalizeLease(&lease, seen, idRaw, tokenRaw, rateRaw)
			return lease, errStartUndecodable
		}
		switch key {
		case "id":
			idRaw = raw
		case "ownerToken":
			tokenRaw = raw
		case "sampleRate":
			rateRaw = raw
		}
	}
	finalizeLease(&lease, seen, idRaw, tokenRaw, rateRaw)

	// The object must close and nothing may follow it.
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return lease, errStartUndecodable
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return lease, errStartUndecodable
	}
	if oversized {
		return lease, errStartUndecodable
	}
	return lease, nil
}

func finalizeLease(lease *startLease, seen map[string]int, idRaw, tokenRaw, rateRaw json.RawMessage) {
	if seen["id"] == 1 {
		if id, ok := parseLeaseID(idRaw); ok {
			lease.id = id
		}
	}
	if seen["ownerToken"] == 1 {
		var tok string
		if err := json.Unmarshal(tokenRaw, &tok); err == nil {
			lease.ownerToken = tok
		}
	}
	if seen["sampleRate"] == 1 {
		if sr, ok := parseSampleRate(rateRaw); ok {
			lease.sampleRate = sr
		}
	}
}

// parseLeaseID accepts what Hex 3.5.0 sends (a JSON number holding a u64) and the string form
// earlier fazai builds assumed. A number's decimal text is kept verbatim: routing it through
// float64 would corrupt ids above 2^53.
func parseLeaseID(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || strings.TrimSpace(s) == "" {
			return "", false
		}
		return s, true
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	if _, err := strconv.ParseUint(string(raw), 10, 64); err != nil {
		return "", false
	}
	return string(raw), true
}
