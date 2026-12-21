package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Bounds for one stale cleanup pass: names read from the private parent, and entries visited
// across every session tree of the pass. A tree the pass cannot finish keeps its marker and is
// retried on a later pass.
const (
	openCodeStaleMaxCandidates   = 4096
	openCodeStaleMaxPassEntries  = 20000
	openCodeStaleReadBatch       = 256
	openCodeStaleMarkerSizeLimit = len(openCodeSessionLockMagic) + 1 + openCodeSessionTokenHexLen + 1
)

// openCodePinShare lets other readers and writers in but denies delete sharing, so while fazai
// holds an object open nobody else can rename, delete or replace it.
const openCodePinShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE

// openCodeAllShare is for fazai's own short-lived second opens of an object it already holds:
// they must not conflict with the DELETE access of its own pin.
const openCodeAllShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// lockOpenCodeSession creates the session root's only marker and keeps it open for the whole
// session. The open handle is the lock: it denies write and delete sharing, so a cleaner's
// exclusive open fails while it is held, and the kernel closes it if the daemon dies. The marker
// is created with CREATE_NEW and held from the instant it exists, so no cleaner can ever see it
// unlocked during preparation. No security attributes are passed: the marker inherits the
// root's protected user-only DACL and its handle is not inheritable by children.
func lockOpenCodeSession(priv *privateDir) (release func() error, retErr error) {
	if priv == nil || priv.root == "" {
		return nil, fmt.Errorf("agent: OpenCode private directory is not initialized")
	}
	if !isOpenCodeSessionDirName(filepath.Base(priv.root)) {
		return nil, fmt.Errorf("agent: OpenCode private directory does not use the session prefix")
	}
	if err := priv.verifyRoot(); err != nil {
		return nil, fmt.Errorf("agent: verify OpenCode private directory before locking: %w", err)
	}
	_, contents, err := newOpenCodeMarkerContents()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(priv.root, openCodeSessionLockName)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("agent: create OpenCode session lock: %w", err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("agent: create OpenCode session lock: %w", err)
	}
	f := os.NewFile(uintptr(h), path)
	keep := false
	defer func() {
		if keep {
			return
		}
		// Close first: the held handle denies the delete. Both failures are reported.
		if err := f.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("agent: close unfinished OpenCode session lock: %w", err))
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("agent: remove unfinished OpenCode session lock: %w", err))
		}
	}()
	if _, err := openCodeCheckMarkerHandle(h); err != nil {
		return nil, fmt.Errorf("agent: verify OpenCode session lock: %w", err)
	}
	// An attribute-only open is not subject to sharing, so winsys can read the security of the
	// marker this handle holds; the name cannot move while the handle denies delete sharing.
	if err := winsys.VerifyPrivate(path); err != nil {
		return nil, fmt.Errorf("agent: verify OpenCode session lock: %w", err)
	}
	if _, err := f.Write(contents); err != nil {
		return nil, fmt.Errorf("agent: write OpenCode session lock: %w", err)
	}
	keep = true
	lock := &openCodeSessionLock{f: f}
	return lock.release, nil
}

type openCodeSessionLock struct {
	mu sync.Mutex
	f  *os.File
}

func (l *openCodeSessionLock) release() error {
	l.mu.Lock()
	f := l.f
	l.f = nil
	l.mu.Unlock()
	if f == nil {
		return nil
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("agent: release OpenCode session lock: %w", err)
	}
	return nil
}

// cleanStaleOpenCodeDirs scans LOCALAPPDATA\fazai\private, resolved exactly as session roots are
// made. It never creates the folder: if it is absent there is nothing to clean.
func cleanStaleOpenCodeDirs(baseEnv []string) error {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	trusted, err := privateBaseRoot(baseEnv)
	if err != nil {
		return fmt.Errorf("agent: no trusted local application data folder; stale OpenCode session directories left in place: %w", err)
	}
	return openCodeStaleCleaner{}.clean(trusted)
}

type openCodeStaleCleaner struct {
	// beforeRemove is used only by tests to act while the marker is held, before any removal.
	beforeRemove func(root string)
	// maxPassEntries overrides openCodeStaleMaxPassEntries in tests.
	maxPassEntries int
}

func (c openCodeStaleCleaner) clean(trusted string) error {
	// Pin the trusted root, then each folder below it in order, each opened without following a
	// reparse point and held without delete sharing. Every component of a later path is then a
	// pinned plain directory, so no path below is resolved through a link. An absent component
	// means there is nothing to clean.
	var pins []*os.File
	defer func() {
		for _, p := range pins {
			_ = p.Close()
		}
	}()
	top, _, err := openCodePinDir(trusted, false)
	if err != nil {
		return fmt.Errorf("agent: open local application data folder for stale OpenCode cleanup: %w", err)
	}
	pins = append(pins, top)
	parentPath := trusted
	for _, name := range privateParent {
		parentPath = filepath.Join(parentPath, name)
		pin, _, err := openCodePinDir(parentPath, false)
		if openCodeWindowsGone(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("agent: open private folder for stale OpenCode cleanup: %w", err)
		}
		pins = append(pins, pin)
	}
	if _, err := winsys.VerifyPrivateDir(trusted, privateParent...); err != nil {
		return fmt.Errorf("agent: private folder is not verified; stale OpenCode session directories left in place: %w", err)
	}

	names, complete, err := openCodeReadNames(pins[len(pins)-1], openCodeStaleMaxCandidates)
	if err != nil {
		return fmt.Errorf("agent: read private folder for stale OpenCode cleanup: %w", err)
	}
	var errs []error
	if !complete {
		errs = append(errs, fmt.Errorf("agent: private folder holds more than %d entries; some stale OpenCode session directories left in place", openCodeStaleMaxCandidates))
	}
	budget := c.maxPassEntries
	if budget <= 0 {
		budget = openCodeStaleMaxPassEntries
	}
	for _, name := range names {
		if !isOpenCodeSessionDirName(name) || winsys.CheckWindowsName(name) != nil {
			continue
		}
		if budget <= 0 {
			errs = append(errs, errors.New("agent: stale OpenCode cleanup reached its entry limit; remaining session directories left in place"))
			break
		}
		budget-- // the candidate root itself
		if _, err := removeOpenCodeMarkedRoot(filepath.Join(parentPath, name), &budget, c.beforeRemove); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// removeOpenCodeMarkedRoot removes one root only if it is a plain private directory holding a
// valid marker no session holds. handled is false, with no error, when the root is skipped:
// unverified, live (marker held), still being made (no marker) or with an unsafe marker. Once the
// marker is held, every deletion goes through a handle to the very object inspected, the marker
// and the root go last, and any failure leaves the marker so the root stays recognizable and is
// retried. beforeRemove is a test hook run while the marker is held.
func removeOpenCodeMarkedRoot(rootPath string, budget *int, beforeRemove func(string)) (handled bool, err error) {
	// The root pin also carries DELETE, so the final removal is of this object, not of whatever
	// the name holds then.
	root, rootID, err := openCodePinDir(rootPath, true)
	if err != nil {
		return false, nil
	}
	defer root.Close()
	// Pinned, the name cannot move; winsys's attribute-only open reads the pinned object's DACL.
	if err := winsys.VerifyPrivate(rootPath); err != nil {
		return false, nil
	}

	markerPath := filepath.Join(rootPath, openCodeSessionLockName)
	marker, markerID, err := openCodeHoldMarker(markerPath)
	if err != nil {
		return false, nil
	}
	defer marker.Close()

	if beforeRemove != nil {
		beforeRemove(rootPath)
	}
	if err := emptyOpenCodeWindowsDir(root, rootPath, 0, markerID, budget); err != nil {
		return true, fmt.Errorf("empty session directory: %w", err)
	}
	if err := openCodeOnlyMarkerRemains(rootPath, rootID, markerID); err != nil {
		return true, fmt.Errorf("verify session directory holds only the lock marker: %w", err)
	}
	// The marker goes only now, through its own exclusive handle, and the root through its pin.
	if err := openCodeDeleteOnClose(marker); err != nil {
		return true, fmt.Errorf("remove session lock marker: %w", err)
	}
	if err := marker.Close(); err != nil {
		return true, fmt.Errorf("remove session lock marker: %w", err)
	}
	if err := openCodeDeleteOnClose(root); err != nil {
		return true, fmt.Errorf("remove session directory: %w", err)
	}
	if err := root.Close(); err != nil {
		return true, fmt.Errorf("remove session directory: %w", err)
	}
	return true, nil
}

// openCodeHoldMarker opens the marker exclusively (no sharing at all, DELETE included) without
// following a reparse point, then checks the held object: a plain regular file with one link,
// owned by and private to the user, holding a valid marker. The returned file holds the lock.
func openCodeHoldMarker(path string) (*os.File, openCodeFileID, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, openCodeFileID{}, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.READ_CONTROL|windows.DELETE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, openCodeFileID{}, err
	}
	f := os.NewFile(uintptr(h), path)
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	info, err := openCodeCheckMarkerHandle(h)
	if err != nil {
		return nil, openCodeFileID{}, err
	}
	if info.FileSizeHigh != 0 || info.FileSizeLow > uint32(openCodeStaleMarkerSizeLimit) {
		return nil, openCodeFileID{}, errors.New("marker is too large")
	}
	if err := openCodeCheckOwner(h); err != nil {
		return nil, openCodeFileID{}, err
	}
	// The exclusive handle denies delete sharing, so the name still refers to this object; the
	// attribute-only open winsys makes is not subject to sharing and reads its DACL.
	if err := winsys.VerifyPrivate(path); err != nil {
		return nil, openCodeFileID{}, err
	}
	contents, err := readOpenCodeMarker(f)
	if err != nil {
		return nil, openCodeFileID{}, err
	}
	if !validOpenCodeMarker(contents) {
		return nil, openCodeFileID{}, errors.New("marker is not valid")
	}
	ok = true
	return f, openCodeIDOf(&info), nil
}

// openCodeCheckMarkerHandle requires a regular disk file that is not a reparse point and has
// exactly one link, so deleting it cannot affect a file elsewhere.
func openCodeCheckMarkerHandle(h windows.Handle) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	t, err := windows.GetFileType(h)
	if err != nil {
		return info, err
	}
	if t != windows.FILE_TYPE_DISK {
		return info, errors.New("marker is not a file on disk")
	}
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return info, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return info, errors.New("marker is not a regular file")
	}
	if info.NumberOfLinks != 1 {
		return info, fmt.Errorf("marker has %d links, want one", info.NumberOfLinks)
	}
	return info, nil
}

// openCodeCheckOwner reads the owner through the held handle: the current user or the system.
func openCodeCheckOwner(h windows.Handle) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	user, err := winsys.CurrentUserSID()
	if err != nil {
		return err
	}
	if owner == nil || !(owner.Equals(user) ||
		owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
		return errors.New("marker is not owned by the current user")
	}
	return nil
}

// openCodeFileID identifies a file on its volume.
type openCodeFileID struct {
	volume, high, low uint32
}

func openCodeIDOf(info *windows.ByHandleFileInformation) openCodeFileID {
	return openCodeFileID{volume: info.VolumeSerialNumber, high: info.FileIndexHigh, low: info.FileIndexLow}
}

// openCodePinDir opens a directory without following a reparse point, denying delete sharing
// for as long as the returned file is open; withDelete adds DELETE access for the final removal.
// It fails for a reparse point or a non-directory.
func openCodePinDir(path string, withDelete bool) (*os.File, openCodeFileID, error) {
	access := uint32(windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	if withDelete {
		access |= windows.DELETE
	}
	f, info, err := openCodeOpenNoFollow(path, access, openCodePinShare)
	if err != nil {
		return nil, openCodeFileID{}, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = f.Close()
		return nil, openCodeFileID{}, &os.PathError{Op: "open", Path: path, Err: winsys.ErrReparse}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = f.Close()
		return nil, openCodeFileID{}, &os.PathError{Op: "open", Path: path, Err: errors.New("not a directory")}
	}
	return f, openCodeIDOf(&info), nil
}

// openCodeOpenNoFollow opens path itself, a reparse point included (never its target), and
// returns the handle with its attributes and identity.
func openCodeOpenNoFollow(path string, access, share uint32) (*os.File, windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, info, err
	}
	h, err := windows.CreateFile(p, access, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, info, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, info, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), info, nil
}

// openCodeDeleteOnClose marks the object f holds for deletion when its last handle closes.
// FILE_DISPOSITION_INFO is a single BOOLEAN, so its buffer is one byte. Windows refuses it for a
// read-only file and for a non-empty directory, which is the conservative outcome here: nothing
// changes the attributes of a file that may also be linked from outside the tree.
func openCodeDeleteOnClose(f *os.File) error {
	deleteFile := byte(1)
	if err := windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo, &deleteFile, 1); err != nil {
		return &os.PathError{Op: "remove", Path: f.Name(), Err: err}
	}
	return nil
}

// openCodeReadNames reads at most limit entry names from an open directory, in batches.
// complete is false when the directory holds more.
func openCodeReadNames(dir *os.File, limit int) (names []string, complete bool, err error) {
	if limit < 0 {
		limit = 0
	}
	for {
		batch, err := dir.Readdirnames(openCodeStaleReadBatch)
		for _, name := range batch {
			if len(names) == limit {
				return names, false, nil
			}
			names = append(names, name)
		}
		if errors.Is(err, io.EOF) {
			return names, true, nil
		}
		if err != nil {
			return names, false, err
		}
	}
}

// emptyOpenCodeWindowsDir removes everything below the held directory dir (at path) except the
// object identified by keep. Each entry is opened as itself without following a reparse point;
// a reparse point of any kind (symlink, junction, mount point or other tag) is deleted as itself
// and never entered. budget is shared by the whole pass: every name listed is paid for when it is
// listed, before anything is removed or entered, and a listing larger than what is left spends
// the rest and stops the pass with the marker kept.
func emptyOpenCodeWindowsDir(dir *os.File, path string, depth int, keep openCodeFileID, budget *int) error {
	if depth >= openCodeSessionMaxTreeDepth {
		return errors.New("directory nesting is too deep")
	}
	// At most the remaining budget plus the marker plus one, which tells "too many" apart; with
	// nothing left, an empty directory still lists cleanly and anything more stops here.
	names, complete, err := openCodeReadNames(dir, *budget+2)
	if err != nil {
		return err
	}
	listed := len(names)
	if depth == 0 {
		for _, name := range names {
			if name == openCodeSessionLockName {
				listed--
			}
		}
	}
	if !complete || listed > *budget {
		*budget = 0
		return errors.New("session directory holds too many entries")
	}
	*budget -= listed
	var errs []error
	for _, name := range names {
		if depth == 0 && name == openCodeSessionLockName {
			continue // checked by identity in openCodeOnlyMarkerRemains
		}
		if winsys.CheckWindowsName(name) != nil {
			errs = append(errs, errors.New("invalid directory entry"))
			continue
		}
		if err := removeOpenCodeWindowsChild(filepath.Join(path, name), depth, keep, budget); err != nil && !openCodeWindowsGone(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeOpenCodeWindowsChild opens one entry as itself with DELETE access, denying delete
// sharing so it cannot be swapped, and deletes that object on close. A directory is emptied
// through the same handle first; an object still open elsewhere without delete sharing refuses
// the open and is reported.
func removeOpenCodeWindowsChild(path string, depth int, keep openCodeFileID, budget *int) error {
	f, info, err := openCodeOpenNoFollow(path,
		windows.DELETE|windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, openCodePinShare)
	if err != nil {
		return err
	}
	defer f.Close()
	if openCodeIDOf(&info) == keep {
		return errors.New("lock marker is linked inside the session tree")
	}
	isReparse := info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
	isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if isDir && !isReparse {
		if err := emptyOpenCodeWindowsDir(f, path, depth+1, keep, budget); err != nil {
			return err
		}
	}
	if err := openCodeDeleteOnClose(f); err != nil {
		return err
	}
	return f.Close()
}

// openCodeOnlyMarkerRemains lists the emptied root through a second open of the same object
// (the pin's listing position is spent) and requires exactly the held marker to remain.
func openCodeOnlyMarkerRemains(rootPath string, rootID, markerID openCodeFileID) error {
	root, info, err := openCodeOpenNoFollow(rootPath, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, openCodeAllShare)
	if err != nil {
		return err
	}
	defer root.Close()
	if openCodeIDOf(&info) != rootID {
		return errors.New("session directory changed")
	}
	names, complete, err := openCodeReadNames(root, 2)
	if err != nil {
		return err
	}
	if !complete || len(names) > 1 {
		return errors.New("unexpected entries remain")
	}
	if len(names) == 0 || names[0] != openCodeSessionLockName {
		return errors.New("lock marker is missing")
	}
	marker, markerInfo, err := openCodeOpenNoFollow(filepath.Join(rootPath, openCodeSessionLockName), windows.FILE_READ_ATTRIBUTES, openCodeAllShare)
	if err != nil {
		return err
	}
	defer marker.Close()
	if openCodeIDOf(&markerInfo) != markerID {
		return errors.New("lock marker changed")
	}
	return nil
}

func openCodeWindowsGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) ||
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}
