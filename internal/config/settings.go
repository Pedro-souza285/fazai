// Package config stores fazai's settings and history under the XDG directories.
// Settings live in $XDG_CONFIG_HOME/fazai/settings.json (default ~/.config); history will
// live under $XDG_DATA_HOME/fazai (M3). Files are 0600 inside 0700 directories, and writes
// go through a temp file + rename: a symlinked settings.json is replaced, never written
// through, and a crash never leaves a half-written file.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
)

const settingsFile = "settings.json"

// maxSettingsSize bounds a plausible settings file; bigger means corrupt, not more settings.
const maxSettingsSize = 1 << 20

// Dirs overrides the directories a Store uses. An empty field resolves to its XDG default.
type Dirs struct {
	Config string // settings; default $XDG_CONFIG_HOME/fazai or ~/.config/fazai
	Data   string // history (from M3); default $XDG_DATA_HOME/fazai or ~/.local/share/fazai
}

// Store keeps fazai's on-disk state.
type Store struct {
	configDir string
	dataDir   string
}

// New resolves dirs to the directories the Store will use. Injected dirs must be absolute;
// relative XDG environment values are ignored, as the spec requires.
func New(dirs Dirs) (*Store, error) {
	cfg, err := xdgDir(dirs.Config, "XDG_CONFIG_HOME", ".config")
	if err != nil {
		return nil, err
	}
	data, err := xdgDir(dirs.Data, "XDG_DATA_HOME", filepath.Join(".local", "share"))
	if err != nil {
		return nil, err
	}
	return &Store{configDir: cfg, dataDir: data}, nil
}

func xdgDir(injected, env, fallback string) (string, error) {
	if injected != "" {
		if !filepath.IsAbs(injected) {
			return "", fmt.Errorf("config: directory %q is not absolute", injected)
		}
		return filepath.Clean(injected), nil
	}
	if base := os.Getenv(env); filepath.IsAbs(base) {
		return filepath.Join(base, "fazai"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve %s (set it or $HOME): %w", env, err)
	}
	return filepath.Join(home, fallback, "fazai"), nil
}

// SettingsPath is the file LoadSettings and SaveSettings use.
func (s *Store) SettingsPath() string {
	return filepath.Join(s.configDir, settingsFile)
}

// LoadSettings reads settings.json, applying each present field over core.DefaultSettings:
// explicit false and zero values are kept, omitted fields stay at their defaults. A missing
// file yields the defaults. A malformed or invalid file yields the defaults plus an error
// naming the file and the problem.
func (s *Store) LoadSettings() (core.Settings, error) {
	path := s.SettingsPath()
	data, err := readSettingsFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return core.DefaultSettings(), nil
	}
	if err != nil {
		return core.DefaultSettings(), err
	}
	set := core.DefaultSettings()
	if err := decodeSettings(data, &set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	if err := Validate(set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	return set, nil
}

// readSettingsFile reads path after checking it cannot block or exhaust memory: the target
// must be a regular file (a symlink is resolved once) bounded by maxSettingsSize.
func readSettingsFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		if info, err = os.Stat(path); err != nil {
			// %v, not %w: a dangling symlink is a broken config, not a missing file.
			return nil, fmt.Errorf("config: %s is a dangling symlink: %v", path, err)
		}
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config: %s is not a regular file", path)
	}
	if info.Size() > maxSettingsSize {
		return nil, fmt.Errorf("config: %s is too large (%d bytes, limit %d)", path, info.Size(), maxSettingsSize)
	}
	return os.ReadFile(path)
}

func decodeSettings(data []byte, set *core.Settings) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 {
		return errors.New("settings file is empty")
	} else if trimmed[0] != '{' {
		return errors.New("settings must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(set); err != nil {
		return fmt.Errorf("cannot parse settings: %w", err)
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return errors.New("unexpected data after the settings object")
	case err != io.EOF:
		return fmt.Errorf("cannot parse settings: %w", err)
	}
	return nil
}

// SaveSettings validates set, then writes it atomically and privately: a 0600 temp file in
// the config dir is synced, renamed over settings.json (replacing any symlink rather than
// writing through it), and the directory is synced.
func (s *Store) SaveSettings(set core.Settings) error {
	if err := Validate(set); err != nil {
		return err
	}
	data, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode settings: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		return fmt.Errorf("config: create settings dir: %w", err)
	}
	if err := os.Chmod(s.configDir, 0o700); err != nil {
		return fmt.Errorf("config: secure settings dir: %w", err)
	}
	tmp, err := os.CreateTemp(s.configDir, ".settings-*.tmp")
	if err != nil {
		return fmt.Errorf("config: create temp settings file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: write settings: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: write settings: %w", err)
	}
	if err := os.Rename(tmpName, s.SettingsPath()); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: replace %s: %w", s.SettingsPath(), err)
	}
	if err := syncDir(s.configDir); err != nil {
		return fmt.Errorf("config: finish settings write: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Validate reports the first problem in set, or nil. Empty means "use the default" only for
// fields where core documents it (model, effort, language); the enums require a real value.
func Validate(s core.Settings) error {
	switch s.Approvals {
	case core.ApproveConsequential, core.ApproveEverything, core.ApproveNothing:
	default:
		return fmt.Errorf("config: approvals %q is not one of consequential, everything, nothing", string(s.Approvals))
	}
	switch s.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("config: effort %q is not one of low, medium, high, xhigh, max", s.Effort)
	}
	if s.ContinueWithin < 0 {
		return fmt.Errorf("config: continue_within %v is negative", s.ContinueWithin)
	}
	switch s.HUDEdge {
	case "top", "bottom":
	default:
		return fmt.Errorf("config: hud_edge %q is not top or bottom", s.HUDEdge)
	}
	if err := checkToken("model", s.Model, 128); err != nil {
		return err
	}
	return checkToken("language", s.Language, 35)
}

// checkToken bounds a free-form hint and keeps whitespace and control characters out of
// values that are passed on command lines and prompts.
func checkToken(field, v string, max int) error {
	if len(v) > max {
		return fmt.Errorf("config: %s is too long (%d chars, limit %d)", field, len(v), max)
	}
	for _, r := range v {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("config: %s %q contains whitespace or control characters", field, v)
		}
	}
	return nil
}
