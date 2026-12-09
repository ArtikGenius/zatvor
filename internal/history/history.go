// Package history is the local event history of Zatvor: tunnel drops,
// freezes, closes, leaks, failovers. It lives in one JSON-lines file in the
// daemon's data directory and never leaves the machine (no telemetry).
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// Event kinds.
const (
	KindTunnelDown = "tunnel_down"
	KindTunnelUp   = "tunnel_up"
	KindFrozen     = "frozen"
	// KindCut: a group's network was cut through the helper; its apps stay
	// open (stage 3a, OnProblem "block").
	KindCut = "cut"
	// KindFreezeFailed: a group should be frozen, but no process of it
	// could be (an error other than access denied); once per episode.
	KindFreezeFailed = "freeze_failed"
	KindResumed      = "resumed"
	KindClosed       = "closed"
	KindLeak         = "leak"
	KindFailover     = "failover"
	KindProfile      = "profile"
)

// File is the name of the history file in the daemon's data directory.
const File = "history.jsonl"

// MaxBytes is the size at which the file is rotated. Files keeps three
// files in all: File, File.1 and File.2.
const (
	MaxBytes = 5 << 20
	Files    = 3
)

// Event is one history entry.
type Event struct {
	At    time.Time
	Kind  string
	Group string
	Apps  []string
	// Reason is a short code or phrase (a leak's reason, a switch's cause);
	// never a secret.
	Reason string
	// Dur is the length of the pause a tunnel_up ends (and of other timed
	// events).
	Dur time.Duration
	// Exit is the exit country or label the event concerns, when known.
	Exit string
	// Safe marks an app action (AppAction) taken in safe mode: it was only
	// recorded, no process was frozen, resumed or closed.
	Safe bool
}

// AppAction reports whether kind is an action on the apps' processes:
// one that safe mode only records.
func AppAction(kind string) bool {
	switch kind {
	case KindFrozen, KindFreezeFailed, KindResumed, KindClosed:
		return true
	}
	return false
}

// eventJSON is Event on disk and on the wire; Dur is in milliseconds.
type eventJSON struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Group  string    `json:"group,omitempty"`
	Apps   []string  `json:"apps,omitempty"`
	Reason string    `json:"reason,omitempty"`
	DurMs  int64     `json:"durMs,omitempty"`
	Exit   string    `json:"exit,omitempty"`
	Safe   bool      `json:"safe,omitempty"`
}

func (e Event) MarshalJSON() ([]byte, error) {
	return json.Marshal(eventJSON{e.At, e.Kind, e.Group, e.Apps, e.Reason, e.Dur.Milliseconds(), e.Exit, e.Safe})
}

func (e *Event) UnmarshalJSON(b []byte) error {
	var j eventJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*e = Event{j.At, j.Kind, j.Group, j.Apps, j.Reason, time.Duration(j.DurMs) * time.Millisecond, j.Exit, j.Safe}
	return nil
}

// Log is the history file. It is safe for concurrent use.
type Log struct {
	path string
	max  int64 // rotation size; tests lower it
	now  func() time.Time

	mu   sync.Mutex
	f    *os.File
	size int64
}

// Open opens (creating it when missing) the history at path. A torn or
// corrupt last line is never fatal: it is skipped when reading, and the
// next event starts on its own line.
func Open(path string) (*Log, error) {
	l := &Log{path: path, max: MaxBytes, now: time.Now}
	if err := l.openLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

// openLocked opens the file for appending. When it does not end in a
// newline (a torn last write) a newline is appended first, so the torn
// line stays a skipped line of its own.
func (l *Log) openLocked() error {
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return fmt.Errorf("history: %w", err)
	}
	l.f, l.size = f, st.Size()
	if l.size > 0 {
		var last [1]byte
		if r, err := os.Open(l.path); err == nil {
			_, err = r.ReadAt(last[:], l.size-1)
			r.Close()
			if err == nil && last[0] != '\n' {
				if n, err := f.Write([]byte{'\n'}); err == nil {
					l.size += int64(n)
				}
			}
		}
	}
	return nil
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// A nil *Log is a history that records nothing.
//
// Add appends e (At zero: now). It is best effort: the history is a
// convenience, so a write error loses the event and never breaks the
// caller. Each event is one write of one line on an O_APPEND file.
func (l *Log) Add(e Event) {
	if l == nil {
		return
	}
	if e.At.IsZero() {
		e.At = l.now()
	}
	e.At = e.At.UTC()
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.size > 0 && l.size+int64(len(line)) > l.max {
		l.rotateLocked()
		if l.f == nil {
			return
		}
	}
	n, err := l.f.Write(line)
	l.size += int64(n)
	if err != nil {
		// A partial line is closed so the next event starts on its own.
		if n > 0 {
			if m, _ := l.f.Write([]byte{'\n'}); m > 0 {
				l.size += int64(m)
			}
		}
	}
}

// rotateLocked shifts File.1 to File.2 (dropping the old File.2) and File
// to File.1, then opens a fresh File. On a failed rename the current file
// is truncated instead of growing without bound.
func (l *Log) rotateLocked() {
	l.f.Close()
	l.f = nil
	_ = os.Remove(rotated(l.path, Files-1))
	for i := Files - 1; i >= 1; i-- {
		from := l.path
		if i > 1 {
			from = rotated(l.path, i-1)
		}
		if err := os.Rename(from, rotated(l.path, i)); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(from) // never grow past the cap
		}
	}
	_ = l.openLocked()
}

func rotated(path string, i int) string { return fmt.Sprintf("%s.%d", path, i) }

// Since returns the events at or after t, oldest first, from the current
// file and its rotated parts. Lines that do not parse are skipped.
func (l *Log) Since(t time.Time) []Event {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Event
	for i := Files - 1; i >= 0; i-- {
		p := l.path
		if i > 0 {
			p = rotated(l.path, i)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) != nil || e.Kind == "" || e.At.IsZero() {
				continue
			}
			if !e.At.Before(t) {
				out = append(out, e)
			}
		}
	}
	return out
}

// Last returns the last n events, oldest first.
func (l *Log) Last(n int) []Event {
	ev := l.Since(time.Time{})
	if len(ev) > n {
		ev = ev[len(ev)-n:]
	}
	return ev
}
