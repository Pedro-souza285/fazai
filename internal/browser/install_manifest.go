package browser

import (
	"encoding/json"
	"fmt"
)

type installHostManifest struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Path           string   `json:"path"`
	Type           string   `json:"type"`
	AllowedOrigins []string `json:"allowed_origins"`
}

// installManifest encodes the native messaging host manifest. hostPath is what the browser
// starts: the POSIX wrapper on Linux, fazai.exe itself on Windows. Only the fazai extension's
// exact origin may connect.
func installManifest(hostPath string) ([]byte, error) {
	data, err := json.MarshalIndent(installHostManifest{
		Name:           HostName,
		Description:    "fazai browser integration",
		Path:           hostPath,
		Type:           "stdio",
		AllowedOrigins: []string{hostExtensionOrigin()},
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("browser install: encode host manifest: %w", err)
	}
	return append(data, '\n'), nil
}
