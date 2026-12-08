package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
	"github.com/ArtikGenius/zatvor/internal/helper/server"
	"github.com/ArtikGenius/zatvor/internal/rotlog"
)

const (
	stateFile = "state.json"
	logFile   = "helper.log"
)

// Security descriptors of the state directories. The owner is
// Administrators (SYSTEM and an elevated admin may both set it), the DACL
// is protected: %ProgramData%\Zatvor gives users read only, the helper
// directory gives users nothing.
const (
	sddlZatvorDir = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"
	sddlHelperDir = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
)

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// config is what startHelper needs.
type config struct {
	pipe     string
	trustDir string
	dirs     []dirSpec // created and secured in order; the last is the state dir
}

type dirSpec struct {
	path, sddl string
}

func defaultConfig() (config, error) {
	exe, err := os.Executable()
	if err != nil {
		return config{}, err
	}
	pd, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return config{}, fmt.Errorf("ProgramData: %w", err)
	}
	zd := filepath.Join(pd, "Zatvor")
	return config{
		pipe:     pipe.DefaultName,
		trustDir: filepath.Dir(exe),
		dirs:     []dirSpec{{zd, sddlZatvorDir}, {filepath.Join(zd, "helper"), sddlHelperDir}},
	}, nil
}

func (c config) stateDir() string { return c.dirs[len(c.dirs)-1].path }

// helper is a running helper: server plus listener.
type helper struct {
	srv    *server.Server
	ln     *pipe.Listener
	logf   func(string, ...any)
	done   chan struct{} // closed when acceptLoop returns
	quit   chan struct{} // closed by stop
	prunes sync.WaitGroup
}

func newLogger(stateDir string, extra io.Writer) *log.Logger {
	w := io.Writer(rotlog.New(filepath.Join(stateDir, logFile), rotlog.Max))
	if extra != nil {
		w = io.MultiWriter(w, extra)
	}
	return log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// startHelper secures the state directory, replays the state and starts
// listening. A failed replay apply does not stop the helper: status shows
// wfp "error" and zatvord falls back to freezing.
func startHelper(c config, extraLog io.Writer) (*helper, error) {
	for _, d := range c.dirs {
		if err := secureDir(d.path, d.sddl); err != nil {
			return nil, fmt.Errorf("state directory: %w", err)
		}
	}
	lg := newLogger(c.stateDir(), extraLog)
	logf := lg.Printf
	logf("zatvor-helper %s starting (pid %d)", version, os.Getpid())
	backend, err := newNetBackend()
	if err != nil {
		return nil, fmt.Errorf("network backend: %w", err)
	}
	srv := server.New(server.Deps{
		Admit:    server.CallerCheck{Dir: c.trustDir}.Admit,
		Verify:   server.CallerCheck{Dir: c.trustDir}.Verify,
		Apply:    backend.Apply,
		Reset:    backend.Reset,
		Proc:     server.WinProcOps{},
		State:    server.FileStore{Path: filepath.Join(c.stateDir(), stateFile)},
		Sessions: server.LogonSessions,
		Clock:    server.RegistryBoot{},
		Version:  version,
		Logf:     logf,
	})
	if err := srv.Start(); err != nil {
		logf("helper: replay: %v", err)
	}
	ln, err := pipe.Listen(c.pipe, pipe.SDDL)
	if err != nil {
		return nil, err
	}
	h := &helper{srv: srv, ln: ln, logf: logf, done: make(chan struct{}), quit: make(chan struct{})}
	go h.acceptLoop()
	logf("helper: listening on %s", c.pipe)
	return h, nil
}

func (h *helper) acceptLoop() {
	defer close(h.done)
	for {
		c, err := h.ln.Accept()
		if errors.Is(err, pipe.ErrClosed) {
			return
		}
		if err != nil {
			h.logf("helper: accept: %v", err)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		go h.srv.Serve(c)
	}
}

// stop stops accepting. Blocks stay (they are state, not process).
func (h *helper) stop() {
	close(h.quit)
	_ = h.ln.Close()
	h.prunes.Wait()
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
	}
	h.logf("helper: stopped; blocks kept")
}

// secureDir creates dir if needed and makes it ours: it must be a real
// directory (no reparse point: a junction planted by a user would redirect
// our writes and our DACL change), then it gets owner Administrators and the
// protected DACL of sddl, set through the same handle. If the directory
// existed with another owner (a user may pre-create folders in
// %ProgramData%), the files in it are not ours and are removed.
func secureDir(dir, sddl string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	p16, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p16, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a plain directory", dir)
	}
	cur, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: owner: %w", dir, err)
	}
	owner, _, err := cur.Owner()
	trusted := err == nil && owner != nil &&
		(owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid))
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	newOwner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		newOwner, nil, dacl, nil); err != nil {
		return fmt.Errorf("%s: set security: %w", dir, err)
	}
	if !trusted {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() {
				if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
					return fmt.Errorf("%s had another owner; removing its files: %w", dir, err)
				}
			}
		}
	}
	return nil
}

// runService runs under the service manager.
func runService(stderr io.Writer) int {
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		fmt.Fprintf(stderr, "zatvor-helper: this is the %s service; the service manager starts it (--console is for system tests)\n", serviceName)
		return 2
	}
	if err := svc.Run(serviceName, &service{}); err != nil {
		return 1
	}
	return 0
}

type service struct{}

func (*service) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending}
	c, err := defaultConfig()
	if err != nil {
		return true, 1
	}
	h, err := startHelper(c, nil)
	if err != nil {
		// The log may not exist yet; the service manager records the exit code.
		if lg := tryLog(c); lg != nil {
			lg.Printf("helper: start failed: %v", err)
		}
		return true, 1
	}
	s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}
	for req := range r {
		switch req.Cmd {
		case svc.Interrogate:
			s <- req.CurrentStatus
		case svc.Stop, svc.Shutdown:
			s <- svc.Status{State: svc.StopPending}
			h.stop()
			return false, 0
		case svc.SessionChange:
			// The notification's session id is not used: x/sys reads
			// EventData after the handler returned, so it may be stale.
			// Owners whose logon session is gone are pruned instead.
			if req.EventType == windows.WTS_SESSION_LOGOFF {
				h.logoff()
			}
		}
	}
	return false, 0
}

// logoffPrunes are the delays after a logoff at which owners whose logon
// session is gone are pruned: the LSA logon session can outlive the
// notification while the user's last processes exit.
var logoffPrunes = []time.Duration{0, 10 * time.Second, time.Minute}

// logoff prunes dead logons now and again later, until the helper stops.
func (h *helper) logoff() {
	h.prunes.Add(1)
	go func() {
		defer h.prunes.Done()
		for _, d := range logoffPrunes {
			select {
			case <-h.quit:
				return
			case <-time.After(d):
			}
			if err := h.srv.PruneLogons(); err != nil {
				h.logf("helper: pruning logons after a logoff: %v", err)
			}
		}
	}()
}

// tryLog opens the log if the state directory exists, for errors before
// startHelper set it up.
func tryLog(c config) *log.Logger {
	if fi, err := os.Stat(c.stateDir()); err != nil || !fi.IsDir() {
		return nil
	}
	return newLogger(c.stateDir(), nil)
}

// runConsole runs the helper in the foreground until Ctrl+C (system tests).
func runConsole(o options, stdout, stderr io.Writer) int {
	c, err := defaultConfig()
	if err != nil {
		fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
		return 1
	}
	if o.pipe != "" {
		c.pipe = o.pipe
	}
	if o.trustDir != "" {
		c.trustDir = o.trustDir
	}
	if o.stateDir != "" {
		c.dirs = []dirSpec{{o.stateDir, sddlHelperDir}}
	}
	h, err := startHelper(c, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "zatvor-helper: listening on %s\n", c.pipe)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	h.stop()
	return 0
}

// runCleanup removes every WFP object of our provider, state.json and the
// volatile boot key.
func runCleanup(stdout, stderr io.Writer) int {
	c, err := defaultConfig()
	if err != nil {
		fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
		return 1
	}
	backend, err := newNetBackend()
	if err == nil {
		err = backend.Cleanup()
	}
	if err != nil {
		fmt.Fprintf(stderr, "zatvor-helper: cleanup: %v\n", err)
		return 1
	}
	if err := os.Remove(filepath.Join(c.stateDir(), stateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "zatvor-helper: removing state: %v\n", err)
		return 1
	}
	if err := (server.RegistryBoot{}).DeleteBootKey(); err != nil {
		fmt.Fprintf(stderr, "zatvor-helper: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "zatvor-helper: cleanup done")
	return 0
}
