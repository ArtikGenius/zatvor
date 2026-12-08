// Package fsm is the per-group protection automaton. It is pure and
// deterministic: no I/O, no goroutines, no clock reads. The manager feeds it
// inputs (with their own timestamps) and executes the returned actions.
package fsm

import (
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

// State is the automaton state of one group of protected apps.
type State string

const (
	StateIdle     State = "idle"     // no matched process is running
	StateChecking State = "checking" // running, no verdict of this generation yet, not frozen
	StateOK       State = "ok"
	StateSuspect  State = "suspect" // frozen, waiting
	StatePaused   State = "paused"  // protection paused by the user until a time; nothing frozen
	StateClosed   State = "closed"  // closed after the timer, until the next positive verdict
	StateOff      State = "off"     // protection disabled or the network is trusted
)

// InputKind enumerates what the manager can feed the automaton.
type InputKind int

const (
	AppsRunning InputKind = iota + 1
	AppsGone
	Verdict
	TunnelDown
	NetChange
	Sleep
	Wake
	UserPause
	UserResume
	CloseNow
	Tick
	Disable
	Enable
	Trusted
	Untrusted
	// Adopt: the manager restarted and found processes of this group in
	// the freeze journal. The group enters suspect (frozen) and needs a
	// fresh ok verdict like any freeze; the close timer runs (D3).
	Adopt
	// Keep: keep this group frozen for the current episode: its close
	// timer is cancelled until it leaves suspect. Nothing is persisted.
	Keep
)

// Input is one event. At is the manager's clock reading. Gen is used by
// Verdict only. Until is used by UserPause only.
type Input struct {
	Kind    InputKind
	At      time.Time
	Gen     uint64
	Verdict rules.Verdict
	// Reason is why a Bad verdict is bad, as a reason code (ReasonDNSConfig);
	// empty is not_allowed.
	Reason string
	Until  time.Time
}

// ActionKind enumerates what the manager must do.
type ActionKind int

const (
	Freeze    ActionKind = iota + 1 // suspend every process of the group
	Resume                          // resume the group
	Close                           // terminate the group (never resume first)
	WantProbe                       // probe again: at once after an event, on the trouble cadence after an unknown verdict
	Notify                          // tell the user; Reason says why
)

// Action is one instruction for the manager.
type Action struct {
	Kind   ActionKind
	Reason string
}

// View is a read-only snapshot for the API and UI.
type View struct {
	State   State
	Since   time.Time
	CloseAt *time.Time // set only while frozen and not keepFrozen
	Reason  string     // stable English code, see the reason* constants
	Gen     uint64
}

const (
	reasonTunnelDown    = "tunnel_down"
	reasonNotAllowed    = "not_allowed"
	reasonUnknown       = "unknown"
	reasonUnknownTwice  = "unknown_twice"
	reasonSleep         = "sleep"
	reasonUserPause     = "user_pause"
	reasonNetworkChange = "network_change"
	reasonClosedTimeout = "closed_timeout"
	reasonClosedByUser  = "closed_by_user"
	reasonTrusted       = "trusted"
	reasonDisabled      = "disabled"
	reasonRestart       = "restart"

	// ReasonDNSConfig: the exit is allowed, but the running config resolves
	// the group's services outside the tunnel (D5).
	ReasonDNSConfig = "dns_config"
	// ReasonTunnelDown: our tunnel is down; a Bad verdict given without a
	// probe while it is down carries it.
	ReasonTunnelDown = reasonTunnelDown
)

// Group is the automaton of one group. The zero value is not usable; use New.
// A Group may be copied by value to explore transitions.
type Group struct {
	closeAfter time.Duration
	keepFrozen bool
	keepEp     bool // Keep for this episode; cleared when suspect is left

	state  State
	since  time.Time
	reason string
	gen    uint64

	running bool // some matched process runs
	frozen  bool // a Freeze is outstanding

	// latest verdict of the current generation; hasVerdict is false until one
	// arrives. unknowns counts consecutive unknown verdicts of this generation.
	hasVerdict bool
	last       rules.Verdict
	badReason  string // the Reason of the latest Bad verdict
	verdictAt  time.Time
	unknowns   int

	until    time.Time // pause end
	disabled bool
	trusted  bool
}

// New returns a group in idle, generation 0.
func New(closeAfter time.Duration, keepFrozen bool) *Group {
	return &Group{closeAfter: closeAfter, keepFrozen: keepFrozen, state: StateIdle}
}

// View returns the current snapshot.
func (g *Group) View() View {
	v := View{State: g.state, Since: g.since, Reason: g.reason, Gen: g.gen}
	if g.state == StateSuspect && !g.keepFrozen && !g.keepEp {
		c := g.since.Add(g.closeAfter)
		v.CloseAt = &c
	}
	return v
}

func (g *Group) set(s State, at time.Time, reason string) {
	if s != StateSuspect {
		g.keepEp = false
	}
	g.state, g.since, g.reason = s, at, reason
}

// Configure changes the close timer and the "keep frozen" setting without
// touching the state, so a settings change never loses a freeze.
func (g *Group) Configure(closeAfter time.Duration, keepFrozen bool) {
	g.closeAfter, g.keepFrozen = closeAfter, keepFrozen
}

func (g *Group) bumpGen() {
	g.gen++
	g.hasVerdict, g.last, g.unknowns = false, "", 0
}

func (g *Group) record(v rules.Verdict, at time.Time) {
	g.hasVerdict, g.last, g.verdictAt = true, v, at
	if v == rules.Unknown {
		g.unknowns++
	} else {
		g.unknowns = 0
	}
}

func (g *Group) lastOK() bool { return g.hasVerdict && g.last == rules.OK }

// freeze enters suspect with Freeze and Notify.
func (g *Group) freeze(at time.Time, reason string, acts []Action) []Action {
	g.set(StateSuspect, at, reason)
	g.frozen = true
	return append(acts, Action{Kind: Freeze}, Action{Kind: Notify, Reason: reason})
}

// unfreeze emits Resume if a Freeze is outstanding.
func (g *Group) unfreeze(acts []Action) []Action {
	if g.frozen {
		g.frozen = false
		acts = append(acts, Action{Kind: Resume})
	}
	return acts
}

// start is the entry into a running group with a fresh view of the world:
// checking with a probe, or idle when nothing runs.
func (g *Group) start(at time.Time, acts []Action) []Action {
	if !g.running {
		g.set(StateIdle, at, "")
		return acts
	}
	g.set(StateChecking, at, "")
	return append(acts, Action{Kind: WantProbe})
}

// Step applies one input and returns the actions the manager must execute.
func (g *Group) Step(in Input) []Action {
	var acts []Action
	switch g.state {
	case StateOff:
		return g.stepOff(in)
	case StatePaused:
		return g.stepPaused(in)
	}

	switch in.Kind {
	case Disable:
		g.disabled = true
		return g.goOff(in.At, reasonDisabled, acts)
	case Trusted:
		g.trusted = true
		return g.goOff(in.At, reasonTrusted, acts)
	case Enable, Untrusted, UserResume:
		return acts // nothing to do outside off/paused
	case Adopt:
		g.running = true
		if g.state == StateSuspect {
			return acts
		}
		if g.state == StateClosed || g.state == StateIdle || g.state == StateChecking || g.state == StateOK {
			g.bumpGen() // a verdict from before the restart never resumes it
			return g.freeze(in.At, reasonRestart, acts)
		}
		return acts
	case Keep:
		if g.state == StateSuspect {
			g.keepEp = true
		}
		return acts
	case UserPause:
		acts = g.unfreeze(acts)
		g.until = in.Until
		g.bumpGen() // verdicts from before the pause never count
		g.set(StatePaused, in.At, reasonUserPause)
		return acts

	case AppsRunning:
		g.running = true
		switch g.state {
		case StateIdle, StateClosed:
			switch {
			case g.state == StateIdle && g.lastOK() && in.At.Sub(g.verdictAt) <= maxVerdictAge:
				g.set(StateOK, in.At, "")
				return append(acts, Action{Kind: WantProbe})
			case g.state == StateClosed && g.lastOK():
				g.set(StateOK, in.At, "")
			case g.hasVerdict && !g.lastOK():
				return g.freeze(in.At, g.freezeReason(), acts)
			case g.state == StateIdle:
				return g.start(in.At, acts)
			default: // closed, no verdict of this generation yet
				return g.freeze(in.At, g.reason, acts)
			}
		}
	case AppsGone:
		g.running = false
		if g.state != StateIdle && g.state != StateClosed {
			acts = g.unfreeze(acts) // the frozen processes are gone; keep the books balanced
			g.set(StateIdle, in.At, "")
		}

	case Verdict:
		if in.Gen != g.gen {
			return acts // stale (K14)
		}
		return g.onVerdict(in, acts)

	case TunnelDown, Sleep:
		reason := reasonTunnelDown
		if in.Kind == Sleep {
			reason = reasonSleep
		}
		g.bumpGen() // a probe started before the loss must not resume the group
		g.record(rules.Bad, in.At)
		g.badReason = ""
		if g.state == StateChecking || g.state == StateOK {
			return g.freeze(in.At, reason, acts)
		}
		if g.state == StateIdle {
			g.reason = reason // remembered for K6
		}

	case NetChange, Wake:
		g.bumpGen()
		switch g.state {
		case StateOK:
			g.set(StateChecking, in.At, reasonNetworkChange)
			acts = append(acts, Action{Kind: WantProbe})
		case StateChecking, StateSuspect:
			acts = append(acts, Action{Kind: WantProbe})
		}

	case CloseNow:
		if g.state == StateSuspect {
			return g.closeGroup(in.At, reasonClosedByUser, acts)
		}

	case Tick:
		if g.state == StateSuspect && !g.keepFrozen && !g.keepEp && !in.At.Before(g.since.Add(g.closeAfter)) {
			return g.closeGroup(in.At, reasonClosedTimeout, acts)
		}
	}
	return acts
}

// maxVerdictAge is how old a remembered ok may be to count when apps start.
const maxVerdictAge = 2 * time.Minute

// freezeReason picks the reason for a freeze caused by a remembered verdict.
func (g *Group) freezeReason() string {
	if g.reason == reasonTunnelDown || g.reason == reasonSleep {
		return g.reason
	}
	if g.last == rules.Unknown {
		if g.unknowns >= 2 {
			return reasonUnknownTwice
		}
		return reasonUnknown
	}
	return g.badCause()
}

func (g *Group) badCause() string {
	if g.badReason != "" {
		return g.badReason
	}
	return reasonNotAllowed
}

func (g *Group) closeGroup(at time.Time, reason string, acts []Action) []Action {
	g.frozen = false
	g.set(StateClosed, at, reason)
	return append(acts, Action{Kind: Close}, Action{Kind: Notify, Reason: reason})
}

func (g *Group) onVerdict(in Input, acts []Action) []Action {
	g.record(in.Verdict, in.At)
	g.badReason = ""
	if in.Verdict == rules.Bad {
		g.badReason = in.Reason
	}
	switch g.state {
	case StateIdle:
		if in.Verdict != rules.OK {
			g.reason = "" // remembered verdict, not a tunnel/sleep marker
		}
	case StateChecking, StateOK, StateSuspect:
		switch in.Verdict {
		case rules.OK:
			if g.state != StateOK {
				acts = g.unfreeze(acts)
				g.set(StateOK, in.At, "")
			}
		case rules.Bad:
			if g.state != StateSuspect {
				return g.freeze(in.At, g.badCause(), acts)
			}
		default: // unknown never becomes ok
			if g.unknowns >= 2 && g.state != StateSuspect {
				return g.freeze(in.At, reasonUnknownTwice, acts)
			}
			acts = append(acts, Action{Kind: WantProbe})
		}
	case StateClosed:
		if in.Verdict == rules.OK {
			if g.running {
				g.set(StateOK, in.At, "")
			} else {
				g.set(StateIdle, in.At, "")
			}
		}
	}
	return acts
}

func (g *Group) goOff(at time.Time, reason string, acts []Action) []Action {
	acts = g.unfreeze(acts)
	g.set(StateOff, at, reason)
	return acts
}

func (g *Group) stepOff(in Input) []Action {
	var acts []Action
	switch in.Kind {
	case AppsRunning:
		g.running = true
	case AppsGone:
		g.running = false
	case NetChange, Wake:
		g.bumpGen()
	case Disable:
		g.disabled = true
		g.reason = reasonDisabled
	case Trusted:
		g.trusted = true
		if !g.disabled {
			g.reason = reasonTrusted
		}
	case Enable:
		g.disabled = false
		return g.leaveOff(in.At)
	case Untrusted:
		g.trusted = false
		return g.leaveOff(in.At)
	}
	return acts
}

// leaveOff leaves off only when neither the disable flag nor trust remains.
func (g *Group) leaveOff(at time.Time) []Action {
	if g.disabled || g.trusted {
		g.reason = reasonTrusted
		if g.disabled {
			g.reason = reasonDisabled
		}
		return nil
	}
	g.bumpGen()
	return g.start(at, nil)
}

func (g *Group) stepPaused(in Input) []Action {
	switch in.Kind {
	case AppsRunning:
		g.running = true
	case AppsGone:
		g.running = false
	case NetChange, Wake:
		g.bumpGen() // remembered; the pause end bumps again and needs a fresh probe anyway
	case UserPause:
		g.until = in.Until
	case Disable:
		g.disabled = true
		return g.goOff(in.At, reasonDisabled, nil)
	case Trusted:
		g.trusted = true
		return g.goOff(in.At, reasonTrusted, nil)
	case UserResume:
		return g.endPause(in.At)
	case Tick:
		if !in.At.Before(g.until) {
			return g.endPause(in.At)
		}
	}
	return nil
}

func (g *Group) endPause(at time.Time) []Action {
	g.bumpGen()
	acts := g.start(at, nil)
	if g.running {
		acts = append(acts, Action{Kind: Notify, Reason: reasonUserPause})
	}
	return acts
}
