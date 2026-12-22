package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestWindowsReadsTheResources links the object into a small program and asks Windows for each
// resource. The program is only loaded as data.
func TestWindowsReadsTheResources(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module probe\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const version = "v1.2.3-4-gabcdef0"
	if err := run(version, dir); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "probe.exe")
	cmd := exec.Command("go", "build", "-o", exe, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	size, err := windows.GetFileVersionInfoSize(exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	info := make([]byte, size)
	if err := windows.GetFileVersionInfo(exe, 0, size, unsafe.Pointer(&info[0])); err != nil {
		t.Fatal(err)
	}
	var fixed *windows.VS_FIXEDFILEINFO
	n := uint32(0)
	if err := windows.VerQueryValue(unsafe.Pointer(&info[0]), `\`, unsafe.Pointer(&fixed), &n); err != nil {
		t.Fatal(err)
	}
	if fixed.FileVersionMS != 1<<16|2 || fixed.FileVersionLS != 3<<16|4 {
		t.Errorf("file version %#x %#x", fixed.FileVersionMS, fixed.FileVersionLS)
	}
	for key, want := range map[string]string{"ProductName": "fazai", "FileDescription": "fazai", "ProductVersion": version} {
		var p *uint16
		if err := windows.VerQueryValue(unsafe.Pointer(&info[0]), `\StringFileInfo\040904b0\`+key, unsafe.Pointer(&p), &n); err != nil {
			t.Errorf("%s: %v", key, err)
		} else if got := windows.UTF16PtrToString(p); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	mod, err := windows.LoadLibraryEx(exe, 0, windows.LOAD_LIBRARY_AS_DATAFILE)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.FreeLibrary(mod)
	res, err := resources(version)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		h, err := windows.FindResource(mod, windows.ResourceID(r.id), windows.ResourceID(r.typ))
		if err != nil {
			t.Errorf("resource %d/%d: %v", r.typ, r.id, err)
			continue
		}
		data, err := windows.LoadResourceData(mod, h)
		if err != nil || string(data) != string(r.data) {
			t.Errorf("resource %d/%d differs (%d bytes, want %d): %v", r.typ, r.id, len(data), len(r.data), err)
		}
	}

	// The icon as Explorer would load it, at every size.
	path, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		t.Fatal(err)
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	for _, side := range iconSides {
		var icon uintptr
		// ABI: PrivateExtractIconsW(LPCWSTR, int index, int cx, int cy, HICON*, UINT* id, UINT n,
		// UINT flags) returns how many icons it extracted.
		got, _, _ := user32.NewProc("PrivateExtractIconsW").Call(uintptr(unsafe.Pointer(path)), 0, uintptr(side), uintptr(side),
			uintptr(unsafe.Pointer(&icon)), 0, 1, 0)
		if got != 1 || icon == 0 {
			t.Errorf("no icon at %d pixels", side)
			continue
		}
		user32.NewProc("DestroyIcon").Call(icon)
	}
}
