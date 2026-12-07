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
	// partial: the handle opened but the image or the command line could
	// not be read. Such a detail is never cached, so the next scan reads
	// again: an app matched by its path or its arguments must not stay
	// unmatched for its whole life after one failed read.
	partial bool
}

// The image and command-line reads (tests replace them to fail once).
var (
	readImage   = imageName
	readCmdline = commandLine
)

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
		id, d, ok := t.read(e.ProcessID, int(e.ParentProcessID))
		if !ok {
			continue // PID reused between snapshot and open
		}
		if !d.partial {
			next[id] = d
		}
		out = append(out, Proc{ID: id, PPID: int(e.ParentProcessID), Image: d.image, Cmdline: d.cmdline, Elevated: d.elevated})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	t.cache = next
	return out, nil
}

// read opens the process once and takes creation time, parent PID, image
// and command line from that single handle. ok is false when the parent PID
// on the handle disagrees with the snapshot (the PID was reused).
func (t *table) read(pid uint32, snapPPID int) (sysapi.ProcID, detail, bool) {
	id := sysapi.ProcID{PID: int(pid)}
	var d detail
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err == nil {
		defer windows.CloseHandle(h)
		var created, exited, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
			id.Created = time.Unix(0, created.Nanoseconds())
		}
		var pbi windows.PROCESS_BASIC_INFORMATION
		var ret uint32
		if st := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &ret); st == nil {
			if !ParentAgrees(snapPPID, int(pbi.InheritedFromUniqueProcessId)) {
				return id, d, false
			}
		} else {
			id.Created = time.Time{} // parent not verifiable: no tree link
		}
		if c, ok := t.cache[id]; ok {
			d = c
			return id, d, true
		}
		var imgOK, cmdOK bool
		d.image, imgOK = readImage(h)
		d.cmdline, cmdOK = readCmdline(h)
		d.partial = !imgOK || !cmdOK
	}
	// Probe only: the handle is closed at once and nothing is suspended.
	if ph, perr := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, pid); perr == nil {
		windows.CloseHandle(ph)
	} else if errors.Is(perr, windows.ERROR_ACCESS_DENIED) {
		d.elevated = true
	}
	return id, d, true
}

// imageName is the full image path; ok is false when it could not be read.
func imageName(h windows.Handle) (string, bool) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}

// commandLine is the process's command line; ok is false when the read
// failed (an empty command line read without error is ok). Without the
// information class (before Windows 8.1) it is "" and ok: reading again
// would not help.
func commandLine(h windows.Handle) (string, bool) {
	if procNtQueryInformationProcess.Find() != nil {
		return "", true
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
				return "", true
			}
			return windows.UTF16ToString(unsafe.Slice(us.Buffer, int(us.Length)/2)), true
		case windows.STATUS_INFO_LENGTH_MISMATCH, windows.STATUS_BUFFER_OVERFLOW, windows.STATUS_BUFFER_TOO_SMALL:
			if ret <= size {
				ret = size * 2
			}
			size = ret
		default:
			return "", false
		}
	}
	return "", false
}

func created(pid int) (time.Time, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, err
	}
	defer windows.CloseHandle(h)
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, c.Nanoseconds()), nil
}
