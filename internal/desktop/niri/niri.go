// Package niri implements desktop.Windows over niri's IPC socket ($NIRI_SOCKET): one JSON request
// per connection, one JSON reply line.
package niri

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// ErrUnavailable means NIRI_SOCKET is unset or unreachable (not running under niri).
var ErrUnavailable = errors.New("niri: IPC unavailable (NIRI_SOCKET unset or unreachable)")

// Client talks to niri. The zero value uses $NIRI_SOCKET.
type Client struct {
	Socket string // overrides $NIRI_SOCKET
}

var _ desktop.Windows = (*Client)(nil)

// Available reports whether a niri socket is configured.
func (c *Client) Available() bool { return c.socket() != "" }

func (c *Client) socket() string {
	if c != nil && c.Socket != "" {
		return c.Socket
	}
	return strings.TrimSpace(os.Getenv("NIRI_SOCKET"))
}

type window struct {
	ID          uint64  `json:"id"`
	Title       string  `json:"title"`
	AppID       string  `json:"app_id"`
	PID         int     `json:"pid"`
	Focused     bool    `json:"is_focused"`
	Floating    bool    `json:"is_floating"`
	WorkspaceID *uint64 `json:"workspace_id"`
	Layout      *struct {
		TileSize               [2]float64  `json:"tile_size"`
		TilePosInWorkspaceView *[2]float64 `json:"tile_pos_in_workspace_view"`
	} `json:"layout"`
}

type workspace struct {
	ID       uint64  `json:"id"`
	Idx      int     `json:"idx"`
	Name     *string `json:"name"`
	Output   *string `json:"output"`
	IsActive bool    `json:"is_active"`
}

type output struct {
	Name    string `json:"name"`
	Logical *struct {
		X, Y          float64
		Width, Height float64
	} `json:"logical"`
}

// Request sends a bare request ("Windows", "FocusedOutput", …) and decodes Ok.<request> into out.
func (c *Client) Request(ctx context.Context, request string, out any) error {
	line, err := c.call(ctx, request)
	if err != nil {
		return err
	}
	var reply struct {
		Ok  map[string]json.RawMessage `json:"Ok"`
		Err *string                    `json:"Err"`
	}
	if err := json.Unmarshal(line, &reply); err != nil {
		return fmt.Errorf("niri: reply: %w", err)
	}
	if reply.Err != nil {
		return fmt.Errorf("niri: %s", *reply.Err)
	}
	raw, ok := reply.Ok[request]
	if !ok {
		return fmt.Errorf("niri: reply lacks %s", request)
	}
	return json.Unmarshal(raw, out)
}

// Action runs a niri action, e.g. {"FocusWindow":{"id":3}}.
func (c *Client) Action(ctx context.Context, action map[string]any) error {
	line, err := c.call(ctx, map[string]any{"Action": action})
	if err != nil {
		return err
	}
	var reply struct {
		Err *string `json:"Err"`
	}
	if err := json.Unmarshal(line, &reply); err != nil {
		return fmt.Errorf("niri: reply: %w", err)
	}
	if reply.Err != nil {
		return fmt.Errorf("niri: %s", *reply.Err)
	}
	return nil
}

func (c *Client) call(ctx context.Context, request any) ([]byte, error) {
	path := c.socket()
	if path == "" {
		return nil, ErrUnavailable
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	b, _ := json.Marshal(request)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReaderSize(conn, 256<<10).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, err
	}
	return line, nil
}

// List returns every window with its workspace and output; Bounds is set for floating windows on
// active workspaces (niri does not expose tiled positions).
func (c *Client) List(ctx context.Context) ([]desktop.Window, error) {
	var ws []window
	if err := c.Request(ctx, "Windows", &ws); err != nil {
		return nil, err
	}
	var wss []workspace
	if err := c.Request(ctx, "Workspaces", &wss); err != nil {
		return nil, err
	}
	var outs map[string]output
	_ = c.Request(ctx, "Outputs", &outs)
	byID := map[uint64]workspace{}
	for _, w := range wss {
		byID[w.ID] = w
	}
	out := make([]desktop.Window, 0, len(ws))
	for _, w := range ws {
		out = append(out, convert(w, byID, outs))
	}
	return out, nil
}

func convert(w window, wss map[uint64]workspace, outs map[string]output) desktop.Window {
	d := desktop.Window{
		ID:       "niri:" + strconv.FormatUint(w.ID, 10),
		AppID:    w.AppID,
		Title:    w.Title,
		PID:      w.PID,
		Focused:  w.Focused,
		Floating: w.Floating,
	}
	if w.WorkspaceID == nil {
		return d
	}
	ws, ok := wss[*w.WorkspaceID]
	if !ok {
		return d
	}
	d.Workspace = strconv.Itoa(ws.Idx)
	if ws.Name != nil && *ws.Name != "" {
		d.Workspace = *ws.Name
	}
	if ws.Output != nil {
		d.Output = *ws.Output
	}
	if !ws.IsActive || w.Layout == nil || w.Layout.TilePosInWorkspaceView == nil || ws.Output == nil {
		return d
	}
	o, ok := outs[*ws.Output]
	if !ok || o.Logical == nil {
		return d
	}
	p := w.Layout.TilePosInWorkspaceView
	d.Bounds = desktop.Rect{X: o.Logical.X + p[0], Y: o.Logical.Y + p[1], W: w.Layout.TileSize[0], H: w.Layout.TileSize[1]}
	return d
}

// Focused returns the focused window.
func (c *Client) Focused(ctx context.Context) (desktop.Window, bool, error) {
	ws, err := c.List(ctx)
	if err != nil {
		return desktop.Window{}, false, err
	}
	for _, w := range ws {
		if w.Focused {
			return w, true, nil
		}
	}
	return desktop.Window{}, false, nil
}

// FocusedOutput names the output with keyboard focus.
func (c *Client) FocusedOutput(ctx context.Context) (string, error) {
	var o *output
	if err := c.Request(ctx, "FocusedOutput", &o); err != nil {
		return "", err
	}
	if o == nil {
		return "", nil
	}
	return o.Name, nil
}

// Focus focuses a window by id ("niri:<n>") and waits until niri reports it focused.
func (c *Client) Focus(ctx context.Context, id string) error {
	n, err := parseID(id)
	if err != nil {
		return err
	}
	if err := c.Action(ctx, map[string]any{"FocusWindow": map[string]any{"id": n}}); err != nil {
		return err
	}
	for i := 0; i < 15; i++ {
		var w *window
		if err := c.Request(ctx, "FocusedWindow", &w); err == nil && w != nil && w.ID == n {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fmt.Errorf("niri: window %s did not take focus", id)
}

func parseID(id string) (uint64, error) {
	s, ok := strings.CutPrefix(strings.TrimSpace(id), "niri:")
	if !ok {
		return 0, fmt.Errorf("niri: not a niri window id: %q", id)
	}
	return strconv.ParseUint(s, 10, 64)
}
