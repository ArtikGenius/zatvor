//go:build windows

package ptable

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

var (
	ntdll                         = windows.NewLazySystemDLL("ntdll.dll")
	procNtQueryInformationProcess = ntdll.NewProc("NtQueryInformationProcess")
)

// processCommandLineInformation is the NtQueryInformationProcess class that
// returns a UNICODE_STRING with the command line (Windows 8.1 and later).
const processCommandLineInformation = 60

type detail struct {
	image    string
	cmdline  string
	elevated bool
}

type table struct {
	mu    sync.Mutex
	cache map[sysapi.ProcID]detail
}

func newTable() Table { return &table{cache: map[sysapi.ProcID]detail{}} }

func (t *table) Snapshot() ([]Proc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	t.mu.Lock()
	defer t.mu.Unlock()
	next := make(map[sysapi.ProcID]detail, len(t.cache))
	var out []Proc

	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	err = windows.Process32First(snap, &e)
	for ; err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == 0 {
			continue
		}
		id := sysapi.ProcID{PID: int(e.ProcessID), Created: createdOf(e.ProcessID)}
		d, ok := t.cache[id]
		if !ok {
			d = readDetail(e.ProcessID)
		}
		next[id] = d
		out = append(out, Proc{ID: id, PPID: int(e.ParentProcessID), Image: d.image, Cmdline: d.cmdline, Elevated: d.elevated})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	t.cache = next
	return out, nil
}

// createdOf returns the creation time as freeze verifies it, or the zero
// time when the process cannot be opened for query.
func createdOf(pid uint32) time.Time {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return time.Time{}
	}
	return time.Unix(0, created.Nanoseconds())
}

func readDetail(pid uint32) detail {
	var d detail
	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); err == nil {
		d.image = imageName(h)
		d.cmdline = commandLine(h)
		windows.CloseHandle(h)
	}
	// Probe only: the handle is closed at once and nothing is suspended.
	h, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, pid)
	if err == nil {
		windows.CloseHandle(h)
	} else if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		d.elevated = true
	}
	return d
}

func imageName(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func commandLine(h windows.Handle) string {
	if procNtQueryInformationProcess.Find() != nil {
		return ""
	}
	size := uint32(1024)
	for try := 0; try < 3; try++ {
		buf := make([]byte, size)
		var ret uint32
		r, _, _ := procNtQueryInformationProcess.Call(uintptr(h), processCommandLineInformation,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(size), uintptr(unsafe.Pointer(&ret)))
		switch windows.NTStatus(r) {
		case windows.STATUS_SUCCESS:
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			if us.Length == 0 || us.Buffer == nil {
				return ""
			}
			return windows.UTF16ToString(unsafe.Slice(us.Buffer, int(us.Length)/2))
		case windows.STATUS_INFO_LENGTH_MISMATCH, windows.STATUS_BUFFER_OVERFLOW, windows.STATUS_BUFFER_TOO_SMALL:
			if ret <= size {
				ret = size * 2
			}
			size = ret
		default:
			return ""
		}
	}
	return ""
}
