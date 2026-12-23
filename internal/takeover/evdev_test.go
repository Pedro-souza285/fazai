//go:build linux

package takeover

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestClassifyEvdevPrefersUdev(t *testing.T) {
	cases := []struct {
		name string
		udev map[string]string
		want evdevKind
	}{
		{"keyboard", map[string]string{"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1", "ID_INPUT_KEY": "1"}, evdevKeyboard},
		{"touchpad", map[string]string{"ID_INPUT": "1", "ID_INPUT_TOUCHPAD": "1"}, evdevPointer},
		{"combo receiver", map[string]string{"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1", "ID_INPUT_MOUSE": "1"}, evdevBoth},
		{"power button", map[string]string{"ID_INPUT": "1", "ID_INPUT_KEY": "1"}, evdevIgnore},
		{"lid switch", map[string]string{"ID_INPUT": "1", "ID_INPUT_SWITCH": "1"}, evdevIgnore},
		{"accelerometer", map[string]string{"ID_INPUT": "1", "ID_INPUT_ACCELEROMETER": "1", "ID_INPUT_MOUSE": "1"}, evdevIgnore},
	}
	for _, c := range cases {
		if got := classifyEvdev(c.udev, nil, nil, nil); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestClassifyEvdevCapabilityFallback(t *testing.T) {
	// A real laptop keyboard's key bitmap and a mouse's rel bitmap, as sysfs prints them.
	kbd := parseCapBitmap("402000000 3803078f800d001 feffffdfffefffff fffffffffffffffe")
	mouse := parseCapBitmap("1f0000 0 0 0 0")
	rel := parseCapBitmap("1943")
	if got := classifyEvdev(nil, kbd, nil, nil); got != evdevKeyboard {
		t.Errorf("keyboard caps: %v", got)
	}
	if got := classifyEvdev(nil, mouse, rel, nil); got != evdevPointer {
		t.Errorf("mouse caps: %v", got)
	}
	if got := classifyEvdev(nil, parseCapBitmap("10000000000000 0"), nil, nil); got != evdevIgnore {
		t.Errorf("power button caps: %v", got)
	}
}

func TestEvdevTranslation(t *testing.T) {
	tr := &evdevTranslator{kind: evdevBoth}
	var got []Kind
	emit := func(ev Event) { got = append(got, ev.Kind) }
	t0 := time.Unix(100, 0)
	tr.translate(t0, evKey, keyEsc, 1, emit)
	tr.translate(t0, evKey, keyEsc, 2, emit)
	tr.translate(t0, evKey, keyEsc, 0, emit)
	tr.translate(t0, evKey, 30, 1, emit) // KEY_A press
	tr.translate(t0, evKey, 30, 2, emit) // repeat: nothing new
	tr.translate(t0, evKey, 30, 0, emit) // release: nothing new
	tr.translate(t0, evKey, btnMouseFirst, 1, emit)
	tr.translate(t0, evRel, relX, 5, emit)
	tr.translate(t0.Add(time.Millisecond), evRel, relY, 5, emit) // coalesced
	tr.translate(t0.Add(30*time.Millisecond), evRel, relX, 5, emit)
	tr.translate(t0, evRel, relWheel, -1, emit)
	tr.translate(t0, evKey, 0x14a, 1, emit) // BTN_TOUCH: coalesced with motion
	want := []Kind{Escape, Key, Click, Pointer, Pointer, Wheel}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// fakeEvdevTree builds /dev/input, /sys/class/input and /run/udev/data stand-ins with FIFOs as
// device nodes.
func fakeEvdevTree(t *testing.T, devs map[string]map[string]string) (*Runner, map[string]*os.File) {
	t.Helper()
	root := t.TempDir()
	r := &Runner{inputDir: filepath.Join(root, "dev"), sysDir: filepath.Join(root, "sys"), udevDir: filepath.Join(root, "udev"), now: time.Now}
	for _, d := range []string{r.inputDir, r.sysDir, r.udevDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writers := map[string]*os.File{}
	minor := 64
	for name, props := range devs {
		path := filepath.Join(r.inputDir, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		// Physical devices hang off a bus in sysfs; names ending in "-virtual" sit under
		// /devices/virtual like uinput devices do. HID_ID places a device under uhid, as BlueZ does.
		devDir := filepath.Join(root, "devices", "platform", name)
		if strings.HasSuffix(props["NAME"], "virtual") {
			devDir = filepath.Join(root, "devices", "virtual", "input", name)
		}
		if id := props["HID_ID"]; id != "" {
			devDir = filepath.Join(root, "devices", "virtual", "misc", "uhid", id, "input", name)
		}
		_ = os.MkdirAll(devDir, 0o755)
		_ = os.MkdirAll(filepath.Join(r.sysDir, name), 0o755)
		_ = os.Symlink(devDir, filepath.Join(r.sysDir, name, "device"))
		dev := "13:" + itoa(minor)
		minor++
		_ = os.WriteFile(filepath.Join(r.sysDir, name, "dev"), []byte(dev+"\n"), 0o644)
		var udev []byte
		for k, v := range props {
			udev = append(udev, []byte("E:"+k+"="+v+"\n")...)
		}
		_ = os.WriteFile(filepath.Join(r.udevDir, "c"+dev), udev, 0o644)
		// Open a read side first so the writer does not block, keep the writer for the test.
		rd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		wr, err := os.OpenFile(path, os.O_WRONLY, 0)
		_ = rd.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = wr.Close() })
		writers[name] = wr
	}
	return r, writers
}

func itoa(n int) string { return string(rune('0'+n/10%10)) + string(rune('0'+n%10)) }

func writeEvent(t *testing.T, f *os.File, typ, code uint16, value int32) {
	t.Helper()
	b := make([]byte, inputEventSize)
	binary.LittleEndian.PutUint16(b[16:], typ)
	binary.LittleEndian.PutUint16(b[18:], code)
	binary.LittleEndian.PutUint32(b[20:], uint32(value))
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxRunnerReadsDevicesAndReportsHealth(t *testing.T) {
	r, wr := fakeEvdevTree(t, map[string]map[string]string{
		"event0": {"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1"},
		"event1": {"ID_INPUT": "1", "ID_INPUT_TOUCHPAD": "1"},
		"event2": {"ID_INPUT": "1", "ID_INPUT_KEY": "1"}, // power button: ignored
	})
	var mu sync.Mutex
	var events []Event
	var statuses []Health
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- r.Run(ctx, func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}, func(st Health) {
			mu.Lock()
			statuses = append(statuses, st)
			mu.Unlock()
		})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(statuses)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	writeEvent(t, wr["event0"], evKey, keyEsc, 1)
	writeEvent(t, wr["event1"], evAbs, 0, 100)
	// The power button is not a keyboard: the runner must never open it, so the FIFO has no reader.
	if _, err := wr["event2"].Write(make([]byte, inputEventSize)); err == nil {
		t.Fatal("ignored device event2 was opened by the runner")
	}
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) == 0 || !statuses[0].Alive || !statuses[0].Keyboard || !statuses[0].Pointer || statuses[0].Fault != "" {
		t.Fatalf("first status %+v, want healthy keyboard+pointer", statuses)
	}
	kinds := map[Kind]int{}
	for _, ev := range events {
		kinds[ev.Kind]++
	}
	if kinds[Escape] != 1 || kinds[Pointer] != 1 || kinds[Key] != 0 {
		t.Fatalf("events %+v", events)
	}
}

// Without one device class the watcher is never healthy, but Escape from the other still counts.
func TestLinuxRunnerKeepsWatchingWithoutPointer(t *testing.T) {
	r, wr := fakeEvdevTree(t, map[string]map[string]string{"event0": {"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1"}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var last Health
	reported := make(chan struct{})
	escaped := make(chan struct{})
	var once, onceEsc sync.Once
	done := make(chan error, 1)
	go func() {
		done <- r.Run(ctx, func(ev Event) {
			if ev.Kind == Escape {
				onceEsc.Do(func() { close(escaped) })
			}
		}, func(st Health) { last = st; once.Do(func() { close(reported) }) })
	}()
	select {
	case <-reported:
	case err := <-done:
		t.Fatalf("the watcher gave up: %v", err)
	}
	writeEvent(t, wr["event0"], evKey, keyEsc, 1)
	select {
	case <-escaped:
	case err := <-done:
		t.Fatalf("the watcher gave up before Escape: %v", err)
	}
	cancel()
	<-done
	if last.OK() || last.Fault == "" || last.Pointer || !last.Keyboard {
		t.Fatalf("status %+v; a machine with no pointing device must not report healthy", last)
	}
}

func TestLinuxRunnerFailsWithoutAnyDevice(t *testing.T) {
	r, _ := fakeEvdevTree(t, map[string]map[string]string{"event0": {"ID_INPUT": "1", "ID_INPUT_KEY": "1"}})
	var last Health
	if err := r.Run(context.Background(), func(Event) {}, func(st Health) { last = st }); !errors.Is(err, ErrNoDevices) || last.Fault == "" {
		t.Fatalf("err=%v status=%+v", err, last)
	}
}

// TestLiveEvdevHealth runs the real runner on this machine's /dev/input for a moment. It only
// reads; DIVE_LIVE_EVDEV=1.
func TestLiveEvdevHealth(t *testing.T) {
	if os.Getenv("DIVE_LIVE_EVDEV") != "1" {
		t.Skip("set DIVE_LIVE_EVDEV=1 to read the live input devices")
	}
	var mu sync.Mutex
	var last Health
	beats := 0
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	err := New().Run(ctx, func(Event) {}, func(st Health) {
		mu.Lock()
		last = st
		beats++
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	t.Logf("run ended: %v; %d heartbeats; last status %+v", err, beats, last)
	if last.Fault != "" || !last.Keyboard || !last.Pointer || beats < 3 {
		t.Fatal("watcher did not stay healthy on this machine")
	}
	r := New()
	entries, _ := os.ReadDir(r.inputDir)
	for _, e := range entries {
		if k := r.classify(e.Name()); k != evdevIgnore {
			name, _ := os.ReadFile(filepath.Join(r.sysDir, e.Name(), "device", "name"))
			t.Logf("%s: %v (%s)", e.Name(), k, strings.TrimSpace(string(name)))
		}
	}
}

func TestLinuxRunnerVirtualDevicesDoNotCountForHealth(t *testing.T) {
	r, _ := fakeEvdevTree(t, map[string]map[string]string{
		"event0": {"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1", "NAME": "ydotoold-virtual"},
		"event1": {"ID_INPUT": "1", "ID_INPUT_MOUSE": "1"},
	})
	var last Health
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := r.Run(ctx, func(Event) {}, func(st Health) { last = st; cancel() })
	if last.OK() || last.Keyboard || last.Fault == "" {
		t.Fatalf("err=%v status=%+v; a uinput keyboard alone must not make the watcher healthy", err, last)
	}
}

// A Bluetooth LE keyboard and mouse are the user's own hardware, although sysfs lists them under
// /devices/virtual. Other uhid devices come from software and still do not count.
func TestLinuxRunnerCountsBluetoothDevices(t *testing.T) {
	for _, c := range []struct {
		name, keyboard, mouse string
		healthy               bool
	}{
		{"bluetooth", "0005:05AC:0267.0003", "0005:046D:B023.0004", true},
		{"software keyboard on uhid", "0003:1234:5678.0003", "0005:046D:B023.0004", false},
	} {
		r, _ := fakeEvdevTree(t, map[string]map[string]string{
			"event0": {"ID_INPUT": "1", "ID_INPUT_KEYBOARD": "1", "HID_ID": c.keyboard},
			"event1": {"ID_INPUT": "1", "ID_INPUT_MOUSE": "1", "HID_ID": c.mouse},
		})
		ctx, cancel := context.WithCancel(context.Background())
		var first *Health
		_ = r.Run(ctx, func(Event) {}, func(st Health) {
			if first == nil {
				first = &st
			}
			cancel()
		})
		cancel()
		if first == nil || (first.Fault == "") != c.healthy || first.Keyboard != c.healthy || !first.Pointer {
			t.Errorf("%s: first status %+v, want healthy %v", c.name, first, c.healthy)
		}
	}
}
