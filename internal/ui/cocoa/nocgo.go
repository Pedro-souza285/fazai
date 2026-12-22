//go:build darwin && !cgo

package cocoa

import "time"

// Without cgo every call fails, so the package still compiles for `make cross`.

func Available() error { return ErrUnavailable }
func OnMain() bool     { return false }
func Uptime() uint64   { return 0 }

func Start(Handler) error          { return ErrUnavailable }
func Run() error                   { return ErrUnavailable }
func Stop()                        {}
func Finish()                      {}
func Signal()                      {}
func SetTimer(time.Duration) error { return ErrUnavailable }
func StopTimer() error             { return ErrUnavailable }
func Screens() ([]Screen, error)   { return nil, ErrUnavailable }
func Windows() ([]Window, error)   { return nil, ErrUnavailable }

// Font is never made in this build.
type Font struct{}

func NewFont(FontSpec) (*Font, error)                      { return nil, ErrUnavailable }
func (*Font) Close()                                       {}
func (*Font) Width(string) (float64, error)                { return 0, ErrUnavailable }
func (*Font) Draw([]byte, int, int, float64, string) error { return ErrUnavailable }

// Image is never made in this build.
type Image struct{}

func NewImage([]byte, int, int) (*Image, error) { return nil, ErrUnavailable }
func (*Image) Close()                           {}
func (*Image) Pixels() ([]byte, error)          { return nil, ErrUnavailable }

// Panel is never made in this build.
type Panel struct{}

func NewPanel(func(Pointer)) (*Panel, error)        { return nil, ErrUnavailable }
func (*Panel) Present([]byte, int, int, Rect) error { return ErrUnavailable }
func (*Panel) Show(bool) (bool, int, error)         { return false, 0, ErrUnavailable }
func (*Panel) IgnoreMouse(bool) (bool, error)       { return false, ErrUnavailable }
func (*Panel) Hit() (bool, error)                   { return false, ErrUnavailable }
func (*Panel) Close()                               {}

// StatusItem is never made in this build.
type StatusItem struct{}

func NewStatusItem(MenuEvents) (*StatusItem, error) { return nil, ErrUnavailable }
func (*StatusItem) SetIcon(Icon) error              { return ErrUnavailable }
func (*StatusItem) Cancel()                         {}
func (*StatusItem) Close()                          {}

// HotKey is never made in this build.
type HotKey struct{}

func NewHotKey(Key, func(uint64, bool)) (*HotKey, error) { return nil, ErrUnavailable }
func (*HotKey) Close() error                             { return nil }
func SystemHas(Key) bool                                 { return false }

// Prompt is never made in this build.
type Prompt struct{}

func NewPrompt(PromptLook, PromptEvents) (*Prompt, error) { return nil, ErrUnavailable }
func (*Prompt) Show(Rect) (bool, int, error)              { return false, 0, ErrUnavailable }
func (*Prompt) Hide() (bool, bool, error)                 { return false, false, ErrUnavailable }
func (*Prompt) Clear() error                              { return ErrUnavailable }
func (*Prompt) Close()                                    {}
