package winsys

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobProcessIDHeader mirrors the start of JOBOBJECT_BASIC_PROCESS_ID_LIST: two DWORDs, followed
// by an array of ULONG_PTR ids at offset 8 on both 386 and amd64.
type jobProcessIDHeader struct {
	Assigned uint32
	Listed   uint32
}

const (
	jobProcessIDHeaderSize = 8
	jobProcessIDSize       = unsafe.Sizeof(uintptr(0))
	// jobProcessIDHeaderWords is the header's size in ids: 1 on 64-bit, 2 on 32-bit.
	jobProcessIDHeaderWords = jobProcessIDHeaderSize / int(jobProcessIDSize)
)

var (
	_ [jobProcessIDHeaderSize - unsafe.Sizeof(jobProcessIDHeader{})]byte
	_ [unsafe.Sizeof(jobProcessIDHeader{}) - jobProcessIDHeaderSize]byte
)

// IsProcessInJob is not wrapped by x/sys/windows.
var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// jobMemberOps are the real calls for the job behind h. They run only while the Job is open and
// its mutex held, so h stays valid.
func jobMemberOps(h windows.Handle) memberOps {
	return memberOps{
		total: func() (uint32, error) {
			info, err := queryAccounting(h)
			return info.TotalProcesses, err
		},
		list: func() ([]uint32, error) {
			return listProcessIDs(func(room int) ([]uint32, error) { return queryProcessIDs(h, room) })
		},
		open: func(pid uint32) (uintptr, error) {
			p, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
			if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
				// How OpenProcess reports an id that names no process.
				return 0, errProcessGone
			}
			return uintptr(p), err
		},
		member: func(p uintptr) (bool, error) { return processInJob(windows.Handle(p), h) },
		exited: func(p uintptr) (bool, error) {
			ev, err := windows.WaitForSingleObject(windows.Handle(p), 0)
			switch {
			case err != nil:
				return false, err
			case ev == windows.WAIT_OBJECT_0:
				return true, nil
			case ev == uint32(windows.WAIT_TIMEOUT):
				return false, nil
			}
			return false, fmt.Errorf("unexpected wait result %#x", ev)
		},
		close: func(p uintptr) error { return windows.CloseHandle(windows.Handle(p)) },
	}
}

// queryProcessIDs reads the ids of the processes in job h, with room for that many.
func queryProcessIDs(h windows.Handle, room int) ([]uint32, error) {
	if room < 1 || room > maxJobMembers {
		return nil, fmt.Errorf("invalid process id list length %d", room)
	}
	// uintptr elements give the buffer the alignment of the ids.
	buf := make([]uintptr, jobProcessIDHeaderWords+room)
	size := uint32(len(buf)) * uint32(jobProcessIDSize)
	var returned uint32
	var pin runtime.Pinner
	pin.Pin(&buf[0])
	defer pin.Unpin()
	// ABI: buf is a heap JOBOBJECT_BASIC_PROCESS_ID_LIST of size bytes (header and id sizes
	// asserted above), pinned so the uintptr stays valid while the kernel fills it in this call.
	err := windows.QueryInformationJobObject(h, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&buf[0])), size, &returned)
	truncated := errors.Is(err, windows.ERROR_MORE_DATA)
	if err != nil && !truncated {
		return nil, fmt.Errorf("query job process ids: %w", err)
	}
	// ABI: the first 8 bytes of buf are the two DWORD counts; buf is larger and more aligned.
	header := *(*jobProcessIDHeader)(unsafe.Pointer(&buf[0]))
	runtime.KeepAlive(buf)
	return decodeProcessIDs(header.Assigned, header.Listed, buf[jobProcessIDHeaderWords:],
		returned, jobProcessIDHeaderSize, uint32(jobProcessIDSize), truncated)
}

// processInJob reports whether process p belongs to job h or to a job nested in it.
func processInJob(p, h windows.Handle) (bool, error) {
	// LazyProc.Call panics when the export is missing; Find reports it as an error instead.
	if err := procIsProcessInJob.Find(); err != nil {
		return false, fmt.Errorf("find IsProcessInJob: %w", err)
	}
	var in int32
	// ABI: IsProcessInJob(HANDLE, HANDLE, BOOL*); in is a 4-byte BOOL, kept alive for this
	// synchronous call by the conversion in LazyProc.Call's argument list.
	ok, _, err := procIsProcessInJob.Call(uintptr(p), uintptr(h), uintptr(unsafe.Pointer(&in)))
	if ok == 0 {
		return false, fmt.Errorf("is process in job: %w", err)
	}
	return in != 0, nil
}

// Contains reports whether the process behind h belongs to the job. h needs
// PROCESS_QUERY_LIMITED_INFORMATION access. A closed job is ErrClosed.
func (j *Job) Contains(h windows.Handle) (bool, error) {
	if h == 0 || h == windows.InvalidHandle {
		return false, errors.New("job membership of an invalid process handle")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return false, ErrClosed
	}
	return processInJob(h, j.h)
}
