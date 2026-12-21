package hexapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const maxDiscoveryBytes = 64 * 1024

// Info describes a discovered Hex local API instance.
// The bearer token is kept private inside the package so it cannot leak into logs.
type Info struct {
	Port       int
	APIVersion string
}

type endpoint struct {
	info  Info
	token string
}

func (e endpoint) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", e.info.Port)
}

func readDiscovery(ctx context.Context, path string) (endpoint, error) {
	if err := ctx.Err(); err != nil {
		return endpoint{}, err
	}
	if strings.TrimSpace(path) == "" {
		return endpoint{}, fmt.Errorf("empty discovery path: %w", ErrInvalidDiscovery)
	}

	data, err := readDiscoveryFile(path)
	if err != nil {
		return endpoint{}, err
	}
	if err := ctx.Err(); err != nil {
		return endpoint{}, err
	}

	var raw struct {
		Port       int             `json:"port"`
		Token      string          `json:"token"`
		APIVersion json.RawMessage `json:"apiVersion"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		// Do not include raw file bytes in the error since the file contains the bearer token.
		return endpoint{}, fmt.Errorf("parse Hex discovery JSON: %w", ErrInvalidDiscovery)
	}

	if raw.Port < 1 || raw.Port > 65535 {
		return endpoint{}, fmt.Errorf("invalid port %d in Hex discovery: %w", raw.Port, ErrInvalidDiscovery)
	}
	if strings.TrimSpace(raw.Token) == "" || strings.ContainsAny(raw.Token, "\r\n") {
		return endpoint{}, fmt.Errorf("missing or invalid token in Hex discovery: %w", ErrInvalidDiscovery)
	}
	apiVersion, err := parseAPIVersion(raw.APIVersion)
	if err != nil {
		return endpoint{}, fmt.Errorf("missing or invalid apiVersion in Hex discovery: %w", ErrInvalidDiscovery)
	}

	return endpoint{
		info: Info{
			Port:       raw.Port,
			APIVersion: apiVersion,
		},
		token: raw.Token,
	}, nil
}

// parseAPIVersion accepts either a JSON string ("1", "1.0") or a positive JSON number (1).
func parseAPIVersion(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", errors.New("empty")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "", errors.New("blank")
		}
		return s, nil
	}
	var num json.Number
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err != nil {
		return "", err
	}
	v, err := strconv.ParseFloat(num.String(), 64)
	if err != nil || v <= 0 {
		return "", errors.New("non-positive")
	}
	return num.String(), nil
}
