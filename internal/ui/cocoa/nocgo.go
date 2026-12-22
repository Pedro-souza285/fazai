//go:build darwin && !cgo

package cocoa

// Without cgo every call fails, so the package still compiles for `make cross`.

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
