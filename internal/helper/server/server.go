// Package server is the zatvor-helper core: it serves the pipe protocol of
// internal/helper/proto to verified clients, keeps each owner's desired
// block set, persists it in state.json and applies the union of every
// owner's compiled rules.
//
// The core is pure and builds everywhere; the system parts come in through
// Deps. The Windows implementations of those parts (caller check, process
// ops, logon sessions, boot time) live in the _windows.go files of this
// package.
//
// An owner is one user logon: the token user SID plus the logon session
// LUID. A client sees and changes only its own owner's blocks. A client
// that is the CLI (Client.Full false) gets hello and status only.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ArtikGenius/zatvor/internal/helper/proto"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// MaxOwners is the most owners the helper keeps state for.
const MaxOwners = 64

// Connection limits. A connection counts as unverified from its accept
// until Verify answered; until then it costs the helper a goroutine and a
// blocked read, so few may exist, and the first frame must arrive soon.
// A verified client that may only read (zatvor.exe: hello and status) has
// CLITimeout in all, so it cannot hold one of the MaxConns slots.
const (
	MaxUnverified     = 8
	MaxConns          = 32
	FirstFrameTimeout = 5 * time.Second
	CLITimeout        = 10 * time.Second
)

// Conn is one accepted pipe connection. SetDeadline bounds reads and writes
// as on net.Conn (the zero time removes the deadline).
type Conn interface {
	io.Reader
	io.Writer
	io.Closer
	SetDeadline(time.Time) error
}

// Client is a verified pipe client.
type Client struct {
	Owner   string // SID + ":" + logon LUID in hex
	SID     string // token user SID
	Session uint32 // Windows (WTS) session id
	Full    bool   // zatvord.exe; false is the CLI: hello and status only
}

// ProcOps acts on processes for a client: only on processes that run as the
// client's user in the client's session (see CheckTarget). Errors wrap
// ErrNotOwned, sysapi.ErrAccessDenied or sysapi.ErrGone where those apply.
type ProcOps interface {
	Suspend(c Client, id sysapi.ProcID) error
	Resume(c Client, id sysapi.ProcID) error
	Terminate(c Client, id sysapi.ProcID) error
	// Owned returns nil if pid runs as c's user in c's session.
	Owned(c Client, pid int) error
}

// Clock identifies this OS boot. BootID is the same string for the whole
// boot and differs after a reboot (on Windows: a random id kept in a
// volatile registry key). An error means "unknown": the stored state is
// then kept, which keeps blocks rather than lifting them.
type Clock interface {
	BootID() (string, error)
}

// Deps are the server's system parts.
type Deps struct {
	// Admit is the check that needs nothing from the client (on Windows:
	// the client process image). It runs right after accept, before
	// anything is read; an error closes the connection at once. Nil admits.
	Admit func(Conn) error
	// Verify identifies the client of a connection. It is called after the
	// first message was read (Windows impersonates a pipe client only after
	// a read). An error refuses the connection with "forbidden".
	Verify func(Conn) (Client, error)
	// Apply makes the system's blocks exactly the given rules (the union of
	// every owner's), atomically.
	Apply func([]rules.Rule) error
	// Reset resets the TCP connections of the given pids and returns the
	// pids it could not fully reset (connreset.ResetWithLog).
	Reset func([]int) ([]int, error)
	Proc  ProcOps
	// OwnDir is the trusted install directory (the helper's own, where
	// zatvord.exe must live). A block naming a path in it or below is
	// refused (rules.ValidateOutside): Zatvor never blocks itself.
	OwnDir string
	State  StateStore
	// Sessions returns the logon session LUIDs (LogonKey form) that exist
	// now; nil means unknown, and then every owner is kept.
	Sessions func() map[string]bool
	Clock    Clock
	Version  string
	// FirstFrameTimeout bounds the wait for the first frame and Verify;
	// zero is FirstFrameTimeout.
	FirstFrameTimeout time.Duration
	// CLITimeout bounds the whole life of a connection whose client is not
	// Full (zatvor.exe); zero is CLITimeout.
	CLITimeout time.Duration
	// Logf logs; nil is log.Printf. Messages hold no secrets: pids, codes,
	// counts and error texts.
	Logf func(format string, args ...any)
}

// Server is the helper core. It is safe for concurrent Serve calls.
type Server struct {
	deps Deps

	mu    sync.Mutex
	state State
	wfpOK bool

	cmu        sync.Mutex
	conns      int // connections being served
	unverified int // of those, not yet verified
}

// New returns a server; call Start before serving.
func New(d Deps) *Server {
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	if d.FirstFrameTimeout <= 0 {
		d.FirstFrameTimeout = FirstFrameTimeout
	}
	if d.CLITimeout <= 0 {
		d.CLITimeout = CLITimeout
	}
	return &Server{deps: d, state: State{Owners: map[string]OwnerState{}}, wfpOK: true}
}

// Start loads state.json, empties it if it is from another boot (see
// Clock), drops
// owners whose logon session is gone or whose blocks no longer validate,
// saves it and applies the union. An Apply error is returned and shows as
// wfp "error" in status; the state is kept, so a later blocks.set retries.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	boot, berr := s.deps.Clock.BootID()
	st, err := s.deps.State.Load()
	if err != nil {
		s.deps.Logf("helper: state unreadable, starting empty: %v", err)
		st = State{}
	}
	if st.Owners == nil {
		st.Owners = map[string]OwnerState{}
	}
	switch {
	case berr != nil || boot == "":
		s.deps.Logf("helper: this boot is unknown (%v); keeping the stored state", berr)
	case st.Boot != boot:
		if len(st.Owners) > 0 {
			s.deps.Logf("helper: state is from another boot, dropping %d owners", len(st.Owners))
		}
		st.Owners = map[string]OwnerState{}
		st.Boot = boot
	}
	live := s.deps.Sessions()
	for owner, o := range st.Owners {
		switch {
		case live != nil && !live[logonOf(owner)]:
			s.deps.Logf("helper: dropping an owner whose logon session is gone")
			delete(st.Owners, owner)
		case !validOwner(owner, o):
			s.deps.Logf("helper: dropping an owner with invalid state")
			delete(st.Owners, owner)
		}
	}
	for len(st.Owners) > MaxOwners {
		delete(st.Owners, sortedOwners(st)[len(st.Owners)-1])
	}
	s.state = st
	if err := s.deps.State.Save(st); err != nil {
		s.deps.Logf("helper: saving state: %v", err)
	}
	err = s.deps.Apply(union(st))
	s.wfpOK = err == nil
	if err != nil {
		return fmt.Errorf("applying %d owners' blocks: %w", len(st.Owners), err)
	}
	s.deps.Logf("helper: started with %d owners", len(st.Owners))
	return nil
}

// PruneLogons drops the owners whose logon session is gone. The service
// calls it on every logoff notification and again a little later; it never
// trusts the notification's session id (the notification may be stale by
// the time it is read, and a wrong id would lift another user's cuts).
func (s *Server) PruneLogons() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, dropped := pruneDead(s.state, s.deps.Sessions())
	if dropped == 0 {
		return nil
	}
	s.deps.Logf("helper: dropping %d owners whose logon session is gone", dropped)
	return s.commit(next)
}

// pruneDead returns a copy of st without the owners whose logon is not in
// live; a nil live (unknown) keeps everyone.
func pruneDead(st State, live map[string]bool) (State, int) {
	next := st.clone()
	if live == nil {
		return next, 0
	}
	for owner := range next.Owners {
		if !live[logonOf(owner)] {
			delete(next.Owners, owner)
		}
	}
	return next, len(st.Owners) - len(next.Owners)
}

// commit applies next and then saves it. On an Apply error nothing changes
// (the state file and s.state stay as they were). If saving fails after a
// good Apply, the old rules are applied again so the system and the file
// agree. s.mu must be held.
//
// Owners whose logon session is gone are dropped from next first, so a
// missed or misread logoff never keeps a dead logon's blocks.
func (s *Server) commit(next State) error {
	next, _ = pruneDead(next, s.deps.Sessions())
	if err := s.deps.Apply(union(next)); err != nil {
		s.wfpOK = false
		return fmt.Errorf("apply: %w", err)
	}
	s.wfpOK = true
	if err := s.deps.State.Save(next); err != nil {
		if rerr := s.deps.Apply(union(s.state)); rerr != nil {
			s.wfpOK = false
			s.deps.Logf("helper: re-applying the old rules after a failed save: %v", rerr)
		}
		return fmt.Errorf("saving state: %w", err)
	}
	s.state = next
	return nil
}

// Serve serves one connection until it closes, a framing error or a fatal
// protocol error. It closes conn.
//
// Before the client is verified, the connection is cheap to refuse and
// bounded: at most MaxConns connections and MaxUnverified unverified ones
// (others are closed at once), Admit runs before any read (a refusal is a
// "forbidden" reply with id 0, then close), and the first
// frame (at most proto.MaxFirstMessage bytes) and Verify must complete
// within FirstFrameTimeout. A verified client that is not Full is served
// for CLITimeout at most.
func (s *Server) Serve(conn Conn) {
	defer conn.Close()
	defer func() {
		if r := recover(); r != nil {
			s.deps.Logf("helper: connection handler panic: %v", r)
		}
	}()
	if !s.enter() {
		return
	}
	verified := false
	defer func() { s.leave(!verified) }()
	if conn.SetDeadline(time.Now().Add(s.deps.FirstFrameTimeout)) != nil {
		return
	}
	if s.deps.Admit != nil {
		if err := s.deps.Admit(conn); err != nil {
			// Nothing was read: the refusal carries id 0.
			s.deps.Logf("helper: refused a client: %v", err)
			s.reply(conn, 0, nil, &proto.Error{Code: proto.Forbidden, Message: "this client may not use the helper"})
			return
		}
	}
	first, err := proto.ReadFrameMax(conn, proto.MaxFirstMessage)
	if err != nil {
		return
	}
	client, err := s.deps.Verify(conn)
	if err != nil {
		s.deps.Logf("helper: refused a client: %v", err)
		s.reply(conn, requestID(first), nil, &proto.Error{Code: proto.Forbidden, Message: "this client may not use the helper"})
		return
	}
	// zatvord's connection is long-lived; a CLI one ends CLITimeout after
	// it was accepted (counted from now: the first frame came within
	// FirstFrameTimeout).
	deadline := time.Time{}
	if !client.Full {
		deadline = time.Now().Add(s.deps.CLITimeout)
	}
	if conn.SetDeadline(deadline) != nil {
		return
	}
	verified = true
	s.verified()
	hello := false
	for msg := first; ; {
		var req proto.Request
		if err := json.Unmarshal(msg, &req); err != nil {
			s.reply(conn, requestID(msg), nil, &proto.Error{Code: proto.BadRequest, Message: "malformed request"})
		} else {
			res, perr, keep := s.handle(client, &hello, req)
			if s.reply(conn, req.ID, res, perr) != nil || !keep {
				return
			}
		}
		if msg, err = proto.ReadFrame(conn); err != nil {
			return
		}
	}
}

// enter counts a new connection; false means a limit is reached and the
// connection must be closed.
func (s *Server) enter() bool {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.conns >= MaxConns || s.unverified >= MaxUnverified {
		return false
	}
	s.conns++
	s.unverified++
	return true
}

func (s *Server) verified() {
	s.cmu.Lock()
	s.unverified--
	s.cmu.Unlock()
}

func (s *Server) leave(unverified bool) {
	s.cmu.Lock()
	s.conns--
	if unverified {
		s.unverified--
	}
	s.cmu.Unlock()
}

func (s *Server) reply(w io.Writer, id uint64, res any, perr *proto.Error) error {
	resp := proto.Response{ID: id, OK: perr == nil, Error: perr}
	if perr == nil && res != nil {
		b, err := json.Marshal(res)
		if err != nil {
			resp = proto.Response{ID: id, Error: &proto.Error{Code: proto.Internal, Message: "encoding the result"}}
		} else {
			resp.Result = b
		}
	}
	return proto.WriteMessage(w, resp)
}

// requestID reads the id of a message that may not be a valid request.
func requestID(msg []byte) uint64 {
	var r struct {
		ID uint64 `json:"id"`
	}
	_ = json.Unmarshal(msg, &r)
	return r.ID
}

func errorf(code, format string, args ...any) *proto.Error {
	return &proto.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// handle runs one request. keep false closes the connection after the reply.
func (s *Server) handle(c Client, hello *bool, req proto.Request) (res any, perr *proto.Error, keep bool) {
	if req.Op != proto.OpHello && !*hello {
		return nil, errorf(proto.BadRequest, "hello first"), true
	}
	switch req.Op {
	case proto.OpHello:
		var a proto.HelloArgs
		if err := proto.DecodeArgs(req.Args, &a); err != nil {
			return nil, errorf(proto.BadRequest, "hello: %v", err), true
		}
		if a.Proto != proto.Version {
			return nil, errorf(proto.UnsupportedVersion, "helper speaks proto %d, client %d", proto.Version, a.Proto), false
		}
		*hello = true
		return proto.HelloResult{Proto: proto.Version, Version: s.deps.Version}, nil, true
	case proto.OpStatus:
		if err := proto.DecodeArgs(req.Args, &struct{}{}); err != nil {
			return nil, errorf(proto.BadRequest, "status: %v", err), true
		}
		return s.status(c), nil, true
	case proto.OpBlocksSet, proto.OpConnsReset, proto.OpProcSuspend, proto.OpProcResume, proto.OpProcTerminate:
		if !c.Full {
			return nil, errorf(proto.Forbidden, "%s: only zatvord may change state", req.Op), true
		}
	default:
		return nil, errorf(proto.NotFound, "unknown op"), true
	}
	switch req.Op {
	case proto.OpBlocksSet:
		var a proto.BlocksSetArgs
		if err := proto.DecodeArgs(req.Args, &a); err != nil {
			return nil, errorf(proto.BadRequest, "blocks.set: %v", err), true
		}
		if err := a.Validate(); err != nil {
			return nil, errorf(proto.BadRequest, "blocks.set: %v", err), true
		}
		if err := rules.ValidateOutside(a.Blocks, s.deps.OwnDir); err != nil {
			return nil, errorf(proto.BadRequest, "blocks.set: %v", err), true
		}
		if perr := s.setBlocks(c, a.Blocks); perr != nil {
			return nil, perr, true
		}
		return struct{}{}, nil, true
	case proto.OpConnsReset:
		var a proto.ConnsResetArgs
		if err := proto.DecodeArgs(req.Args, &a); err != nil {
			return nil, errorf(proto.BadRequest, "conns.reset: %v", err), true
		}
		if err := a.Validate(); err != nil {
			return nil, errorf(proto.BadRequest, "conns.reset: %v", err), true
		}
		unreset, perr := s.resetConns(c, a.PIDs)
		if perr != nil {
			return nil, perr, true
		}
		return proto.ConnsResetResult{Unreset: unreset}, nil, true
	default: // proc.*
		var id proto.ProcArgs
		if err := proto.DecodeArgs(req.Args, &id); err != nil {
			return nil, errorf(proto.BadRequest, "%s: %v", req.Op, err), true
		}
		if err := proto.ValidateProcID(id); err != nil {
			return nil, errorf(proto.BadRequest, "%s: %v", req.Op, err), true
		}
		op := map[string]func(Client, sysapi.ProcID) error{
			proto.OpProcSuspend:   s.deps.Proc.Suspend,
			proto.OpProcResume:    s.deps.Proc.Resume,
			proto.OpProcTerminate: s.deps.Proc.Terminate,
		}[req.Op]
		if err := op(c, id); err != nil {
			return nil, procError(req.Op, err), true
		}
		return struct{}{}, nil, true
	}
}

func procError(op string, err error) *proto.Error {
	code := proto.Internal
	switch {
	case errors.Is(err, ErrNotOwned):
		code = proto.Forbidden
	case errors.Is(err, sysapi.ErrAccessDenied):
		code = proto.AccessDenied
	case errors.Is(err, sysapi.ErrGone):
		code = proto.Gone
	}
	return errorf(code, "%s: %v", op, err)
}

func (s *Server) status(c Client) proto.StatusResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := proto.StatusResult{Version: s.deps.Version, Owners: len(s.state.Owners), WFP: proto.WFPOK, Blocks: []rules.GroupBlock{}}
	if !s.wfpOK {
		st.WFP = proto.WFPError
	}
	if o, ok := s.state.Owners[c.Owner]; ok {
		st.Blocks = o.Blocks
	}
	return st
}

func (s *Server) setBlocks(c Client, bs []rules.GroupBlock) *proto.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	live := s.deps.Sessions()
	if live != nil && !live[logonOf(c.Owner)] {
		// A request racing its own logoff must not re-add a dead owner.
		return errorf(proto.Forbidden, "blocks.set: the caller's logon session has ended")
	}
	next, _ := pruneDead(s.state, live)
	if len(bs) == 0 {
		delete(next.Owners, c.Owner)
	} else {
		if _, ok := next.Owners[c.Owner]; !ok && len(next.Owners) >= MaxOwners {
			return errorf(proto.Internal, "blocks.set: the helper holds state for too many logons")
		}
		next.Owners[c.Owner] = OwnerState{SID: c.SID, Session: c.Session, Blocks: bs}
	}
	if err := s.commit(next); err != nil {
		s.deps.Logf("helper: blocks.set failed: %v", err)
		return errorf(proto.Internal, "blocks.set: %v", err)
	}
	return nil
}

// resetConns resets the connections of the pids that run as the client's
// user in its session and returns those of them that keep a connection it
// could not reset. Pids that are gone are skipped; any pid of another user
// or session refuses the whole request.
func (s *Server) resetConns(c Client, pids []int) ([]int, *proto.Error) {
	var own []int
	for _, pid := range pids {
		err := s.deps.Proc.Owned(c, pid)
		switch {
		case err == nil:
			own = append(own, pid)
		case errors.Is(err, sysapi.ErrGone):
		default:
			return nil, procError(proto.OpConnsReset, err)
		}
	}
	if len(own) == 0 {
		return nil, nil
	}
	left, err := s.deps.Reset(own)
	if err != nil {
		s.deps.Logf("helper: conns.reset of %d pids failed: %v", len(own), err)
		return nil, errorf(proto.Internal, "conns.reset: %v", err)
	}
	var unreset []int
	for _, pid := range left {
		if slices.Contains(own, pid) && !slices.Contains(unreset, pid) {
			unreset = append(unreset, pid)
		}
	}
	return unreset, nil
}

// union compiles every owner's blocks, in owner order.
func union(st State) []rules.Rule {
	var out []rules.Rule
	for _, owner := range sortedOwners(st) {
		out = append(out, rules.Compile(owner, st.Owners[owner].SID, st.Owners[owner].Blocks)...)
	}
	return out
}

func sortedOwners(st State) []string {
	owners := make([]string, 0, len(st.Owners))
	for o := range st.Owners {
		owners = append(owners, o)
	}
	sort.Strings(owners)
	return owners
}

// logonOf returns the logon LUID part of an owner key.
func logonOf(owner string) string {
	if i := strings.LastIndexByte(owner, ':'); i >= 0 {
		return owner[i+1:]
	}
	return ""
}

// OwnerKey is the owner key of a user SID and a logon session key.
func OwnerKey(sid, logon string) string { return sid + ":" + logon }

func validOwner(owner string, o OwnerState) bool {
	return owner == OwnerKey(o.SID, logonOf(owner)) && o.SID != "" && logonOf(owner) != "" &&
		len(o.Blocks) > 0 && rules.Validate(o.Blocks) == nil
}
