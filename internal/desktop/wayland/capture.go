//go:build linux

package wayland

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"image"
	"os"
	"sort"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

var errScreencopyUnsupported = errors.New("wayland: compositor has no zwlr_screencopy_manager_v1")

// waylandOutput is one wl_output as GDK sees it. Index is its position in registry order, which is
// the order GDK (and therefore MyGo's Screen.Displays IDs) uses on Wayland.
type waylandOutput struct {
	Index        int
	globalName   uint32
	objID        uint32
	Name         string // connector, e.g. "DP-7" (wl_output v4 / xdg-output v2)
	Description  string
	Make, Model  string
	X, Y         int32 // wl_output.geometry position (compositor space)
	ModeW, ModeH int32 // current mode, physical pixels, unrotated panel orientation
	Scale        int32
	Transform    Transform
	LogicalX     int32
	LogicalY     int32
	LogicalW     int32
	LogicalH     int32
	hasLogical   bool
}

// orientedMode returns the physical pixel size in the displayed (rotated) orientation.
func (o waylandOutput) orientedMode() (int32, int32) {
	switch o.Transform {
	case WlTransform90, WlTransform270, WlTransformFlipped90, WlTransformFlipped270:
		return o.ModeH, o.ModeW
	default:
		return o.ModeW, o.ModeH
	}
}

// logicalRect returns the output's logical (DIP) rectangle, deriving it from the mode and integer
// scale when the compositor lacks xdg-output.
func (o waylandOutput) logicalRect() desktop.Rect {
	if o.hasLogical && o.LogicalW > 0 && o.LogicalH > 0 {
		return desktop.Rect{X: float64(o.LogicalX), Y: float64(o.LogicalY), W: float64(o.LogicalW), H: float64(o.LogicalH)}
	}
	w, h := o.orientedMode()
	s := o.Scale
	if s <= 0 {
		s = 1
	}
	return desktop.Rect{X: float64(o.X), Y: float64(o.Y), W: float64(w / s), H: float64(h / s)}
}

type waylandGlobal struct {
	name    uint32
	iface   string
	version uint32
}

type waylandSession struct {
	conn        *wire.Conn
	outputs     []*waylandOutput
	screencopy  uint32 // zwlr_screencopy_manager_v1 object, 0 when absent
	shm         uint32
	shmFormats  map[uint32]bool
	screencopyV uint32
}

func minU32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

// registryGlobals obtains the advertised interfaces without binding any of them.
func registryGlobals(conn *wire.Conn) (uint32, []waylandGlobal, error) {
	registry := conn.NewID()
	if err := conn.Send(wire.DisplayID, 1, (&wire.Args{}).U32(registry)); err != nil {
		return 0, nil, err
	}
	var globals []waylandGlobal
	if err := conn.Roundtrip(func(m wire.Message) error {
		if m.Obj == registry && m.Opcode == 0 {
			r := wire.NewReader(m.Args)
			g := waylandGlobal{name: r.U32(), iface: r.Str(), version: r.U32()}
			if r.Err() != nil {
				return r.Err()
			}
			globals = append(globals, g)
		}
		return nil
	}); err != nil {
		return 0, nil, err
	}
	return registry, globals, nil
}

// openWaylandSession connects, binds outputs (+ xdg-output), wl_shm and screencopy, and waits until
// every output has reported its geometry.
func openWaylandSession(ctx context.Context) (*waylandSession, error) {
	conn, err := wire.Dial(ctx)
	if err != nil {
		return nil, err
	}
	s := &waylandSession{conn: conn, shmFormats: map[uint32]bool{}}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()

	registry, globals, err := registryGlobals(conn)
	if err != nil {
		return nil, err
	}

	bind := func(g waylandGlobal, version uint32) (uint32, error) {
		id := conn.NewID()
		err := conn.Send(registry, 0, (&wire.Args{}).U32(g.name).Str(g.iface).U32(version).U32(id))
		return id, err
	}

	var xdgManager uint32
	for _, g := range globals {
		switch g.iface {
		case "wl_output":
			id, err := bind(g, minU32(g.version, 4))
			if err != nil {
				return nil, err
			}
			s.outputs = append(s.outputs, &waylandOutput{Index: len(s.outputs), globalName: g.name, objID: id, Scale: 1})
		case "zxdg_output_manager_v1":
			if xdgManager == 0 {
				if xdgManager, err = bind(g, minU32(g.version, 3)); err != nil {
					return nil, err
				}
			}
		case "zwlr_screencopy_manager_v1":
			if s.screencopy == 0 {
				s.screencopyV = minU32(g.version, 3)
				if s.screencopy, err = bind(g, s.screencopyV); err != nil {
					return nil, err
				}
			}
		case "wl_shm":
			if s.shm == 0 {
				if s.shm, err = bind(g, 1); err != nil {
					return nil, err
				}
			}
		}
	}

	xdgFor := map[uint32]*waylandOutput{}
	if xdgManager != 0 {
		for _, o := range s.outputs {
			id := conn.NewID()
			if err := conn.Send(xdgManager, 1, (&wire.Args{}).U32(id).U32(o.objID)); err != nil {
				return nil, err
			}
			xdgFor[id] = o
		}
	}
	byObj := map[uint32]*waylandOutput{}
	for _, o := range s.outputs {
		byObj[o.objID] = o
	}

	handle := func(m wire.Message) error {
		r := wire.NewReader(m.Args)
		if o, ok := byObj[m.Obj]; ok {
			switch m.Opcode {
			case 0: // geometry
				o.X, o.Y = r.I32(), r.I32()
				_, _, _ = r.I32(), r.I32(), r.I32() // physical mm, subpixel
				o.Make, o.Model = r.Str(), r.Str()
				o.Transform = Transform(r.I32() & 7)
			case 1: // mode
				flags, w, h := r.U32(), r.I32(), r.I32()
				if flags&1 != 0 {
					o.ModeW, o.ModeH = w, h
				}
			case 3: // scale
				o.Scale = r.I32()
			case 4: // name
				o.Name = r.Str()
			case 5: // description
				o.Description = r.Str()
			}
			return r.Err()
		}
		if o, ok := xdgFor[m.Obj]; ok {
			switch m.Opcode {
			case 0:
				o.LogicalX, o.LogicalY = r.I32(), r.I32()
				o.hasLogical = true
			case 1:
				o.LogicalW, o.LogicalH = r.I32(), r.I32()
			case 3:
				if n := r.Str(); o.Name == "" {
					o.Name = n
				}
			}
			return r.Err()
		}
		if m.Obj == s.shm && m.Opcode == 0 {
			s.shmFormats[r.U32()] = true
			return r.Err()
		}
		return nil
	}
	// Two roundtrips: the first delivers wl_output/xdg-output events, the second catches any late ones.
	for i := 0; i < 2; i++ {
		if err := conn.Roundtrip(handle); err != nil {
			return nil, err
		}
	}
	// Keep only outputs that reported a usable mode.
	kept := s.outputs[:0]
	for _, o := range s.outputs {
		if o.ModeW > 0 && o.ModeH > 0 {
			kept = append(kept, o)
		}
	}
	s.outputs = kept
	sort.SliceStable(s.outputs, func(i, j int) bool { return s.outputs[i].Index < s.outputs[j].Index })
	ok = true
	return s, nil
}

func (s *waylandSession) Close() error { return s.conn.Close() }

// wl_shm formats (wl_shm.format enum; 0 and 1 are special-cased, the rest are DRM fourcc codes).
const (
	shmARGB8888 uint32 = 0
	shmXRGB8888 uint32 = 1
	shmABGR8888 uint32 = 0x34324241 // 'AB24'
	shmXBGR8888 uint32 = 0x34324258 // 'XB24'
)

func shmFormatSupported(f uint32) bool {
	switch f {
	case shmARGB8888, shmXRGB8888, shmABGR8888, shmXBGR8888:
		return true
	}
	return false
}

type screencopyBuffer struct {
	format, width, height, stride uint32
}

// captureOutput copies one output's pixels via zwlr_screencopy_v1 into an RGBA image in the output's
// displayed orientation (wl_output.transform and y-invert applied). The cursor is never drawn.
func (s *waylandSession) captureOutput(o *waylandOutput) (*image.RGBA, error) {
	if s.screencopy == 0 || s.shm == 0 {
		return nil, errScreencopyUnsupported
	}
	c := s.conn
	frame := c.NewID()
	if err := c.Send(s.screencopy, 0, (&wire.Args{}).U32(frame).I32(0).U32(o.objID)); err != nil {
		return nil, err
	}
	defer func() { _ = c.Send(frame, 1, nil) }() // zwlr_screencopy_frame_v1.destroy

	var chosen *screencopyBuffer
	var flags uint32
	bufferDone := false
	for !bufferDone {
		m, err := c.Read()
		if err != nil {
			return nil, err
		}
		if err := c.DispatchCommon(m); err != nil {
			return nil, err
		}
		if m.Obj != frame {
			continue
		}
		r := wire.NewReader(m.Args)
		switch m.Opcode {
		case 0: // buffer (shm)
			b := screencopyBuffer{format: r.U32(), width: r.U32(), height: r.U32(), stride: r.U32()}
			if r.Err() != nil {
				return nil, r.Err()
			}
			if chosen == nil && shmFormatSupported(b.format) {
				bb := b
				chosen = &bb
			}
			if s.screencopyV < 3 {
				bufferDone = true // v1/v2 send exactly one buffer event and expect copy right away
			}
		case 1: // flags
			flags = r.U32()
		case 3: // failed
			return nil, fmt.Errorf("wayland: screencopy failed for output %s", o.Name)
		case 6: // buffer_done (v3)
			bufferDone = true
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("wayland: screencopy offered no supported shm format for output %s", o.Name)
	}
	if chosen.width == 0 || chosen.height == 0 || chosen.stride < chosen.width*4 || chosen.width > 16384 || chosen.height > 16384 {
		return nil, fmt.Errorf("wayland: screencopy buffer has invalid geometry %dx%d stride %d", chosen.width, chosen.height, chosen.stride)
	}
	size := int64(chosen.stride) * int64(chosen.height)

	// A memfd never has a name, so the pixels are never reachable through a file system.
	fd, err := unix.MemfdCreate("fazai-screencopy", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("wayland: allocate screenshot memory: %w", err)
	}
	f := os.NewFile(uintptr(fd), "fazai-screencopy")
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		return nil, err
	}

	pool, buffer := c.NewID(), c.NewID()
	if err := c.SendWithFD(s.shm, 0, (&wire.Args{}).U32(pool).I32(int32(size)), int(f.Fd())); err != nil {
		return nil, err
	}
	if err := c.Send(pool, 0, (&wire.Args{}).U32(buffer).I32(0).I32(int32(chosen.width)).I32(int32(chosen.height)).I32(int32(chosen.stride)).U32(chosen.format)); err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Send(buffer, 0, nil) // wl_buffer.destroy
		_ = c.Send(pool, 1, nil)   // wl_shm_pool.destroy
	}()
	if err := c.Send(frame, 0, (&wire.Args{}).U32(buffer)); err != nil { // copy
		return nil, err
	}
	for {
		m, err := c.Read()
		if err != nil {
			return nil, err
		}
		if err := c.DispatchCommon(m); err != nil {
			return nil, err
		}
		if m.Obj != frame {
			continue
		}
		if m.Opcode == 1 {
			r := wire.NewReader(m.Args)
			flags = r.U32()
		}
		if m.Opcode == 3 {
			return nil, fmt.Errorf("wayland: screencopy failed for output %s", o.Name)
		}
		if m.Opcode == 2 { // ready
			break
		}
	}
	raw := make([]byte, size)
	if _, err := f.ReadAt(raw, 0); err != nil {
		return nil, err
	}
	img := shmToRGBA(raw, *chosen, flags&1 != 0)
	return orientImage(img, o.Transform), nil
}

// shmToRGBA converts a 32-bit wl_shm buffer into RGBA (alpha forced opaque), flipping rows when the
// compositor reports y-invert.
func shmToRGBA(raw []byte, b screencopyBuffer, yInvert bool) *image.RGBA {
	w, h, stride := int(b.width), int(b.height), int(b.stride)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	swapRB := b.format == shmARGB8888 || b.format == shmXRGB8888 // little-endian B,G,R,A in memory
	for y := 0; y < h; y++ {
		srcY := y
		if yInvert {
			srcY = h - 1 - y
		}
		src := raw[srcY*stride : srcY*stride+w*4]
		dst := out.Pix[y*out.Stride : y*out.Stride+w*4]
		for x := 0; x < w*4; x += 4 {
			if swapRB {
				dst[x], dst[x+1], dst[x+2] = src[x+2], src[x+1], src[x]
			} else {
				dst[x], dst[x+1], dst[x+2] = src[x], src[x+1], src[x+2]
			}
			dst[x+3] = 0xff
		}
	}
	return out
}

// orientImage maps a buffer-space image into the output's displayed orientation using the same
// wl_output.transform math as the overlay geometry helpers.
func orientImage(buf *image.RGBA, t Transform) *image.RGBA {
	if t == WlTransformNormal {
		return buf
	}
	bw, bh := buf.Bounds().Dx(), buf.Bounds().Dy()
	ow, oh := bw, bh
	switch t {
	case WlTransform90, WlTransform270, WlTransformFlipped90, WlTransformFlipped270:
		ow, oh = bh, bw
	}
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			p, ok := outputToBuffer(float64(x)+0.5, float64(y)+0.5, float64(ow), float64(oh), t)
			if !ok {
				continue
			}
			sx, sy := int(p[0]), int(p[1])
			if sx < 0 || sy < 0 || sx >= bw || sy >= bh {
				continue
			}
			si := sy*buf.Stride + sx*4
			di := y*out.Stride + x*4
			copy(out.Pix[di:di+4], buf.Pix[si:si+4])
		}
	}
	return out
}

// outputLabel is the human-readable display name ("DP-7 LG ULTRAWIDE").
func (o waylandOutput) outputLabel() string {
	parts := []string{}
	if o.Name != "" {
		parts = append(parts, o.Name)
	}
	if m := strings.TrimSpace(o.Model); m != "" && !strings.EqualFold(m, "unknown") {
		parts = append(parts, m)
	} else if d := strings.TrimSpace(o.Description); d != "" {
		parts = append(parts, d)
	}
	if len(parts) == 0 {
		return fmt.Sprintf("Display %d", o.Index)
	}
	return strings.Join(parts, " ")
}

// Transform is wl_output.transform: rotation counter-clockwise, optionally flipped.
type Transform uint8

const (
	WlTransformNormal     Transform = 0
	WlTransform90         Transform = 1
	WlTransform180        Transform = 2
	WlTransform270        Transform = 3
	WlTransformFlipped    Transform = 4
	WlTransformFlipped90  Transform = 5
	WlTransformFlipped180 Transform = 6
	WlTransformFlipped270 Transform = 7
)

// outputToBuffer maps a point in the displayed (rotated) output image of size w×h to the
// unrotated framebuffer. ok is false for an unknown transform.
func outputToBuffer(x, y, w, h float64, t Transform) (p [2]float64, ok bool) {
	switch t {
	case WlTransformNormal:
		return [2]float64{x, y}, true
	case WlTransform90:
		return [2]float64{y, w - x}, true
	case WlTransform180:
		return [2]float64{w - x, h - y}, true
	case WlTransform270:
		return [2]float64{h - y, x}, true
	case WlTransformFlipped:
		return [2]float64{w - x, y}, true
	case WlTransformFlipped90:
		return [2]float64{y, x}, true
	case WlTransformFlipped180:
		return [2]float64{x, h - y}, true
	case WlTransformFlipped270:
		return [2]float64{h - y, w - x}, true
	}
	return p, false
}
