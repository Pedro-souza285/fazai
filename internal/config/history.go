// Conversation history lives one JSON file per conversation under
// $XDG_STATE_HOME/fazai/history/<id>.json (default ~/.local/state/fazai/history).
// Files hold text and step summaries only: never screenshots, audio, credentials or raw
// Claude/MCP payloads. The same nofollow bounded read and atomic private write as
// settings apply, so corrupt, symlinked, FIFO or oversized files are reported, not read.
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
	"sort"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// historyFormat is the on-disk envelope version; bump when the shape changes.
const historyFormat = 1

// maxHistorySize bounds one conversation file; bigger means corrupt, not more history.
const maxHistorySize = 4 << 20

// maxIDLen bounds a conversation id; ids are opaque, never user-facing paths.
const maxIDLen = 128

const historyDirName = "history"
const historySuffix = ".json"

// storedConversation is the on-disk shape. It mirrors core.Conversation with explicit
// snake_case fields (like settings.json) and a format version, so changes to core's Go
// field names cannot silently change the format.
type storedConversation struct {
	Format   int             `json:"format"`
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Started  time.Time       `json:"started"`
	Updated  time.Time       `json:"updated"`
	Messages []storedMessage `json:"messages"`
}

type storedMessage struct {
	Role string      `json:"role"`
	Text string      `json:"text"`
	Step *storedStep `json:"step,omitempty"`
	At   time.Time   `json:"at"`
}

type storedStep struct {
	ID     string       `json:"id"`
	Tool   string       `json:"tool"`
	Title  string       `json:"title"`
	Detail string       `json:"detail,omitempty"`
	Status string       `json:"status"`
	Error  string       `json:"error,omitempty"`
	Start  time.Time    `json:"start"`
	End    time.Time    `json:"end"`
	Target *storedPoint `json:"target,omitempty"`
}

// storedPoint keeps the nested target in the same lowercase snake_case convention as the
// rest of the file instead of desktop.Point's default Go field names.
type storedPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// HistoryDir is the directory holding one <id>.json file per saved conversation.
func (s *Store) HistoryDir() string {
	return filepath.Join(s.stateDir, historyDirName)
}

func (s *Store) conversationPath(id string) string {
	return filepath.Join(s.HistoryDir(), id+historySuffix)
}

// checkConversationID accepts only path-safe opaque ids: ASCII letters, digits, '-' and
// '_'. Anything else — dots, slashes, separators, control characters — could escape or
// collide inside the history dir and is rejected before a path is ever built.
func checkConversationID(id string) error {
	if id == "" {
		return errors.New("config: conversation id is empty")
	}
	if len(id) > maxIDLen {
		return fmt.Errorf("config: conversation id %q is over %d bytes", id, maxIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c == '-' || c == '_' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
			continue
		}
		return fmt.Errorf("config: conversation id %q is not path-safe (letters, digits, '-' and '_' only)", id)
	}
	return nil
}

// checkHistoryDir verifies the history dir, when it exists, is a real directory and not a
// symlink, so reads never escape the configured location. A missing dir is fine.
func (s *Store) checkHistoryDir() error {
	info, err := os.Lstat(s.HistoryDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: stat history dir: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("config: history dir %s is a symlink; replace it with a real directory", s.HistoryDir())
	}
	if !info.IsDir() {
		return fmt.Errorf("config: %s is not a directory", s.HistoryDir())
	}
	return nil
}

// ListConversations returns one entry per saved conversation, newest first by Updated
// (falling back to Started, then id for a deterministic order on ties). Turns is the true
// count of user messages, not a guess from message count. A missing history dir yields an
// empty list. Corrupt, unreadable or wrongly named files are skipped and their problems
// are returned joined, so one bad file never hides the rest.
func (s *Store) ListConversations() ([]core.ConversationInfo, error) {
	if err := s.checkHistoryDir(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.HistoryDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: list history dir: %w", err)
	}
	var infos []core.ConversationInfo
	var problems []error
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, historySuffix) {
			continue
		}
		path := filepath.Join(s.HistoryDir(), name)
		conv, err := s.loadConversationFile(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		id := strings.TrimSuffix(name, historySuffix)
		if conv.ID != id {
			problems = append(problems, fmt.Errorf("config: %s: stored id %q does not match the file name", path, conv.ID))
			continue
		}
		turns := 0
		for _, m := range conv.Messages {
			if m.Role == core.RoleUser {
				turns++
			}
		}
		infos = append(infos, core.ConversationInfo{
			ID:      conv.ID,
			Title:   conv.Title,
			Started: conv.Started,
			Updated: conv.Updated,
			Turns:   turns,
		})
	}
	sort.SliceStable(infos, func(i, j int) bool {
		a, b := infos[i], infos[j]
		if at, bt := convSortTime(a), convSortTime(b); !at.Equal(bt) {
			return at.After(bt)
		}
		return a.ID < b.ID
	})
	return infos, errors.Join(problems...)
}

func convSortTime(i core.ConversationInfo) time.Time {
	if !i.Updated.IsZero() {
		return i.Updated
	}
	return i.Started
}

// LoadConversation reads one saved conversation. The id must be path-safe and match the
// id stored in the file. A missing file returns an error wrapping fs.ErrNotExist; a
// corrupt or inconsistent file returns an error naming it.
func (s *Store) LoadConversation(id string) (core.Conversation, error) {
	if err := checkConversationID(id); err != nil {
		return core.Conversation{}, err
	}
	if err := s.checkHistoryDir(); err != nil {
		return core.Conversation{}, err
	}
	conv, err := s.loadConversationFile(s.conversationPath(id))
	if err != nil {
		return core.Conversation{}, err
	}
	if conv.ID != id {
		return core.Conversation{}, fmt.Errorf("config: %s: stored id %q does not match the file name", s.conversationPath(id), conv.ID)
	}
	return conv, nil
}

func (s *Store) loadConversationFile(path string) (core.Conversation, error) {
	data, err := readPrivateFile(path, maxHistorySize)
	if err != nil {
		return core.Conversation{}, err
	}
	sc, err := decodeConversation(data)
	if err != nil {
		return core.Conversation{}, fmt.Errorf("config: %s: %w", path, err)
	}
	conv := fromStored(sc)
	if err := validateConversation(conv); err != nil {
		return core.Conversation{}, fmt.Errorf("config: %s: %w", path, err)
	}
	return conv, nil
}

// SaveConversation validates c and writes it atomically and privately, replacing any
// previous file (or a symlink, never through it) for the same id. A conversation whose
// encoding exceeds maxHistorySize is rejected before anything on disk changes.
func (s *Store) SaveConversation(c core.Conversation) error {
	if err := validateConversation(c); err != nil {
		return err
	}
	sc := toStored(c)
	data, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode conversation %q: %w", c.ID, err)
	}
	data = append(data, '\n')
	if len(data) > maxHistorySize {
		return fmt.Errorf("config: encoded conversation %q is %d bytes, over the %d-byte limit", c.ID, len(data), maxHistorySize)
	}
	return writePrivateFile(s.HistoryDir(), s.conversationPath(c.ID), ".history-*.tmp", "history", data)
}

// DeleteConversation removes the saved file for id. Deleting is idempotent: a missing
// file is a no-op, so callers can fire-and-forget cleanup. Only a regular file is
// removed — a symlink, directory or other non-regular file is an error and is left alone.
func (s *Store) DeleteConversation(id string) error {
	if err := checkConversationID(id); err != nil {
		return err
	}
	if err := s.checkHistoryDir(); err != nil {
		return err
	}
	path := s.conversationPath(id)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: stat conversation %q: %w", id, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config: %s is not a regular file; refusing to delete it", path)
	}
	if err := os.Remove(path); err != nil {
		// An external removal between Lstat and Remove keeps the delete idempotent.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: delete conversation %q: %w", id, err)
	}
	if err := syncDir(s.HistoryDir()); err != nil {
		return fmt.Errorf("config: finish delete of conversation %q: %w", id, err)
	}
	return nil
}

// decodeConversation parses one history file: a single JSON object in the current format
// version. Empty, non-object and trailing data are rejected like in settings; unknown
// fields are ignored so newer files still load.
func decodeConversation(data []byte) (storedConversation, error) {
	var sc storedConversation
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 {
		return sc, errors.New("history file is empty")
	} else if trimmed[0] != '{' {
		return sc, errors.New("history file must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&sc); err != nil {
		return sc, fmt.Errorf("cannot parse history file: %w", err)
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return sc, errors.New("unexpected data after the history object")
	case err != io.EOF:
		return sc, fmt.Errorf("cannot parse history file: %w", err)
	}
	if sc.Format != historyFormat {
		return sc, fmt.Errorf("history format %d is not supported (want %d)", sc.Format, historyFormat)
	}
	return sc, nil
}

// validateConversation reports the first problem that makes c unsafe or inconsistent to
// store or hand back: a bad id, reversed timestamps, an unknown role, or a malformed step.
func validateConversation(c core.Conversation) error {
	if err := checkConversationID(c.ID); err != nil {
		return err
	}
	if !c.Started.IsZero() && !c.Updated.IsZero() && c.Updated.Before(c.Started) {
		return fmt.Errorf("config: conversation %q is updated %v before it started %v", c.ID, c.Updated, c.Started)
	}
	for i, m := range c.Messages {
		switch m.Role {
		case core.RoleUser, core.RoleAssistant:
			if m.Step != nil {
				return fmt.Errorf("config: conversation %q message %d has role %q but carries a step", c.ID, i, m.Role)
			}
		case core.RoleStep:
			if m.Step == nil {
				return fmt.Errorf("config: conversation %q message %d has role step but no step", c.ID, i)
			}
			if err := validateStep(c.ID, i, m.Step); err != nil {
				return err
			}
		default:
			return fmt.Errorf("config: conversation %q message %d has unknown role %q", c.ID, i, m.Role)
		}
	}
	return nil
}

func validateStep(convID string, i int, st *core.Step) error {
	if st.ID == "" {
		return fmt.Errorf("config: conversation %q message %d step has no id", convID, i)
	}
	if st.Tool == "" {
		return fmt.Errorf("config: conversation %q message %d step %q has no tool", convID, i, st.ID)
	}
	switch st.Status {
	case core.StepRunning, core.StepOK, core.StepFailed, core.StepDenied:
	default:
		return fmt.Errorf("config: conversation %q message %d step %q has unknown status %q", convID, i, st.ID, st.Status)
	}
	if !st.Start.IsZero() && !st.End.IsZero() && st.End.Before(st.Start) {
		return fmt.Errorf("config: conversation %q message %d step %q ends %v before it starts %v", convID, i, st.ID, st.End, st.Start)
	}
	return nil
}

func toStored(c core.Conversation) storedConversation {
	sc := storedConversation{
		Format:  historyFormat,
		ID:      c.ID,
		Title:   c.Title,
		Started: c.Started,
		Updated: c.Updated,
	}
	if c.Messages != nil {
		sc.Messages = make([]storedMessage, len(c.Messages))
		for i, m := range c.Messages {
			sc.Messages[i] = storedMessage{Role: string(m.Role), Text: m.Text, At: m.At, Step: toStoredStep(m.Step)}
		}
	}
	return sc
}

func toStoredStep(s *core.Step) *storedStep {
	if s == nil {
		return nil
	}
	return &storedStep{
		ID:     s.ID,
		Tool:   s.Tool,
		Title:  s.Title,
		Detail: s.Detail,
		Status: string(s.Status),
		Error:  s.Error,
		Start:  s.Start,
		End:    s.End,
		Target: toStoredPoint(s.Target),
	}
}

func toStoredPoint(p *desktop.Point) *storedPoint {
	if p == nil {
		return nil
	}
	return &storedPoint{X: p.X, Y: p.Y}
}

func fromStored(sc storedConversation) core.Conversation {
	c := core.Conversation{
		ID:      sc.ID,
		Title:   sc.Title,
		Started: sc.Started,
		Updated: sc.Updated,
	}
	if sc.Messages != nil {
		c.Messages = make([]core.Message, len(sc.Messages))
		for i, m := range sc.Messages {
			c.Messages[i] = core.Message{Role: core.Role(m.Role), Text: m.Text, At: m.At, Step: fromStoredStep(m.Step)}
		}
	}
	return c
}

func fromStoredStep(s *storedStep) *core.Step {
	if s == nil {
		return nil
	}
	return &core.Step{
		ID:     s.ID,
		Tool:   s.Tool,
		Title:  s.Title,
		Detail: s.Detail,
		Status: core.StepStatus(s.Status),
		Error:  s.Error,
		Start:  s.Start,
		End:    s.End,
		Target: fromStoredPoint(s.Target),
	}
}

func fromStoredPoint(p *storedPoint) *desktop.Point {
	if p == nil {
		return nil
	}
	return &desktop.Point{X: p.X, Y: p.Y}
}
