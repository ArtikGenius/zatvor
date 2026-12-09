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
	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/ArtikGenius/zatvor/internal/helper/pipe"
	"github.com/ArtikGenius/zatvor/internal/helper/server"
	"github.com/ArtikGenius/zatvor/internal/rotlog"
)

const (
	stateFile = "state.json"
	logFile   = "helper.log"
)

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// config is what startHelper needs.
type config struct {
	pipe     string
	trustDir string
	dirs     []dirSpec // created and secured in order; the last is the state dir
}

type dirSpec struct {
	path      string
	usersRead bool // Users may read and traverse (%ProgramData%\Zatvor)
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
		dirs:     []dirSpec{{zd, true}, {filepath.Join(zd, "helper"), false}},
	}, nil
}

func (c config) stateDir() string { return c.dirs[len(c.dirs)-1].path }

// helper is a running helper: server plus listener.
type helper struct {
	srv    *server.Server
	ln     *pipe.Listener
	net    netBackend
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
	// Until the state directory is secure there is no log file: messages
	// about securing it are kept and logged once it is.
	var early []string
	for _, d := range c.dirs {
		if err := secureDir(d.path, d.usersRead, func(f string, a ...any) { early = append(early, fmt.Sprintf(f, a...)) }); err != nil {
			return nil, fmt.Errorf("state directory: %w", err)
		}
	}
	lg := newLogger(c.stateDir(), extraLog)
	logf := lg.Printf
	for _, m := range early {
		logf("%s", m)
	}
	logf("zatvor-helper %s starting (pid %d)", version, os.Getpid())
	backend := newNetBackend(logf)
	srv := server.New(server.Deps{
		Admit:    server.CallerCheck{Dir: c.trustDir}.Admit,
		Verify:   server.CallerCheck{Dir: c.trustDir}.Verify,
		OwnDir:   c.trustDir,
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
		backend.Close()
		return nil, err
	}
	h := &helper{srv: srv, ln: ln, net: backend, logf: logf, done: make(chan struct{}), quit: make(chan struct{})}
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
	h.net.Close()
	h.logf("helper: stopped; blocks kept")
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
		eventLogError(fmt.Sprintf("zatvor-helper: start failed: %v", err))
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

// eventLogError reports a start failure to the Application event log. The
// helper's own log is not used: the failure may be that its directory is
// not safe to write to.
func eventLogError(msg string) {
	l, err := eventlog.Open(serviceName)
	if err != nil {
		return
	}
	defer l.Close()
	_ = l.Error(1, msg)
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
		c.dirs = []dirSpec{{o.stateDir, false}}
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
// volatile boot key. It tries every step even if one fails, and exits 1 if
// any did.
func runCleanup(stdout, stderr io.Writer) int {
	code := 0
	fail := func(format string, a ...any) {
		fmt.Fprintf(stderr, "zatvor-helper: "+format+"\n", a...)
		code = 1
	}
	backend := newNetBackend(func(string, ...any) {})
	if err := backend.Cleanup(); err != nil {
		fail("cleanup: %v", err)
	}
	backend.Close()
	if c, err := defaultConfig(); err != nil {
		fail("%v", err)
	} else if err := os.Remove(filepath.Join(c.stateDir(), stateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fail("removing state: %v", err)
	}
	if err := (server.RegistryBoot{}).DeleteBootKey(); err != nil {
		fail("%v", err)
	}
	if code == 0 {
		fmt.Fprintln(stdout, "zatvor-helper: cleanup done")
	}
	return code
}
