package browser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// InstallBrowsers names the browsers Install accepts besides "all", in install order.
func InstallBrowsers() []string { return registryBrowserNames() }

// Install registers fazai's native messaging host for browser ("chrome", "chromium", "edge",
// "brave", "helium" or "all") for the current user. The manifest names executable itself, an
// absolute fazai.exe the browser starts with the extension origin as its first argument; no
// shell wrapper is involved. It is written atomically to %LOCALAPPDATA%\fazai\browser, a
// directory private to the user, and each browser family's HKCU NativeMessagingHosts key gets a
// default value naming it. localAppData overrides the profile folder (tests); empty means the
// shell's LocalAppData known folder, never the environment variable.
//
// Install returns the manifest path followed by each registry key written, as HKCU\…, and on
// failure returns what was written before it. Repeating an install rewrites the same contents.
func Install(localAppData, executable, browser string) ([]string, error) {
	return installWindows(localAppData, executable, browser, writeLocalManifest, hkcuRegistry{})
}

func installWindows(localAppData, executable, browser string, write manifestWriter, reg registryWriter) ([]string, error) {
	keys, err := selectRegistryKeys(browser)
	if err != nil {
		return nil, err
	}
	exe, err := resolveWindowsExecutable(executable)
	if err != nil {
		return nil, err
	}
	root, err := localAppDataRoot(localAppData)
	if err != nil {
		return nil, err
	}
	return installRegistered(root, exe, keys, write, reg)
}

func localAppDataRoot(override string) (string, error) {
	root := override
	if root == "" {
		var err error
		root, err = windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
		if err != nil {
			return "", fmt.Errorf("browser install: find the LocalAppData folder: %w", err)
		}
	}
	if err := checkRawWindowsPath(root); err != nil {
		return "", fmt.Errorf("browser install: LocalAppData folder: %w", err)
	}
	return root, nil
}

// resolveWindowsExecutable checks the path exactly as given before touching the file system,
// resolves links so the manifest does not depend on one that later moves, and checks the result
// again: the resolved path is what the browser will run.
func resolveWindowsExecutable(path string) (string, error) {
	if err := checkWindowsExecutablePath(path); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("browser install: resolve executable %s: %w", path, err)
	}
	if err := checkWindowsExecutablePath(resolved); err != nil {
		return "", fmt.Errorf("browser install: resolved executable: %w", err)
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", fmt.Errorf("browser install: stat executable %s: %w", resolved, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("browser install: executable %s is not a regular file", resolved)
	}
	return resolved, nil
}

func checkWindowsExecutablePath(path string) error {
	if err := checkHostExecutableText(path); err != nil {
		return err
	}
	if err := checkRawWindowsPath(path); err != nil {
		return fmt.Errorf("browser install: executable: %w", err)
	}
	return nil
}

// writeLocalManifest writes root\fazai\browser\<HostName>.json. Missing directories are created
// private to the user and existing ones must already be private; the file is private from
// creation and replaces the old one by an atomic rename relative to the pinned directory. The
// browser runs as the same user, so it can read it.
func writeLocalManifest(root string, data []byte) (string, error) {
	dir, err := winsys.MkdirPrivate(root, "fazai", "browser")
	if err != nil {
		return "", fmt.Errorf("browser install: manifest directory: %w", err)
	}
	name := HostName + ".json"
	if err := winsys.WritePrivateFile(dir, name, data); err != nil {
		return "", fmt.Errorf("browser install: write manifest: %w", err)
	}
	return filepath.Join(dir, name), nil
}

// hkcuRegistry writes HKEY_CURRENT_USER through x/sys/windows/registry. HKCU\Software is shared
// between 32- and 64-bit views, so no WOW64 flag is needed for the browsers to see the key.
type hkcuRegistry struct{}

func (hkcuRegistry) SetDefault(key, value string) (err error) {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, k.Close()) }()
	return k.SetStringValue("", value)
}

func (hkcuRegistry) Default(key string) (value string, valueType uint32, err error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err != nil {
		return "", 0, err
	}
	defer func() { err = errors.Join(err, k.Close()) }()
	return k.GetStringValue("")
}
