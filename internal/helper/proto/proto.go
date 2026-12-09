// Package proto is the zatvor-helper pipe protocol: framing, message types,
// op names, error codes and argument validation. It is pure and builds
// everywhere; zatvord (internal/helper/client) and the helper
// (internal/helper/server) share it.
//
// A message is a 4-byte little-endian length followed by that many bytes of
// JSON, at most MaxMessage. A request is {"id":n,"op":"...","args":{...}};
// the response carries the same id and either "ok":true with "result" or
// "ok":false with "error":{"code","message"}.
package proto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/ArtikGenius/zatvor/internal/helper/rules"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// Version is the protocol version. The helper and zatvord ship together
// and must match (D7).
const Version = 1

// MaxMessage is the largest message body in bytes (1 MiB).
const MaxMessage = 1 << 20

// MaxFirstMessage is the largest first message of a connection: it is
// read before the client is verified, and the first message must be hello,
// which is tiny.
const MaxFirstMessage = 4 << 10

// MaxPIDs is the most pids one conns.reset may name.
const MaxPIDs = 4096

// ErrTooLarge: a frame announced or carried more than MaxMessage bytes.
var ErrTooLarge = errors.New("proto: message larger than 1 MiB")

// Ops.
const (
	OpHello         = "hello"
	OpStatus        = "status"
	OpBlocksSet     = "blocks.set"
	OpConnsReset    = "conns.reset"
	OpProcSuspend   = "proc.suspend"
	OpProcResume    = "proc.resume"
	OpProcTerminate = "proc.terminate"
)

// Error codes on the wire. They never reach the UI: zatvord's helper
// client turns them into its own status and API codes, so they are not
// api.Codes().
const (
	BadRequest         = "bad_request"
	Forbidden          = "forbidden"
	UnsupportedVersion = "unsupported_version"
	NotFound           = "not_found"
	AccessDenied       = "access_denied"
	Gone               = "gone"
	Internal           = "internal"
)

// WFP states in StatusResult.
const (
	WFPOK    = "ok"
	WFPError = "error"
)

type Request struct {
	ID   uint64          `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

type Response struct {
	ID     uint64          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Error is a failed response's error; it is also a Go error on the client.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return "helper: " + e.Code + ": " + e.Message }

type HelloArgs struct {
	Proto int `json:"proto"`
}

type HelloResult struct {
	Proto   int    `json:"proto"`
	Version string `json:"version"`
}

// StatusResult: Owners is the number of owners the helper holds state for;
// Blocks are the caller's own blocks only.
type StatusResult struct {
	Version string             `json:"version"`
	Owners  int                `json:"owners"`
	Blocks  []rules.GroupBlock `json:"blocks"`
	WFP     string             `json:"wfp"`
}

// BlocksSetArgs replaces the caller owner's whole block set.
type BlocksSetArgs struct {
	Blocks []rules.GroupBlock `json:"blocks"`
}

// Validate checks the blocks with rules.Validate.
func (a BlocksSetArgs) Validate() error { return rules.Validate(a.Blocks) }

// ConnsResetResult: Unreset are the pids (among those asked for) that keep
// a connection the helper cannot reset (IPv6, or the table could not be
// read); a block does not cover them yet.
type ConnsResetResult struct {
	Unreset []int `json:"unreset,omitempty"`
}

type ConnsResetArgs struct {
	PIDs []int `json:"pids"`
}

// Validate: 1..MaxPIDs pids, each a valid Windows pid (1..MaxUint32).
func (a ConnsResetArgs) Validate() error {
	if len(a.PIDs) == 0 || len(a.PIDs) > MaxPIDs {
		return fmt.Errorf("pids: need 1..%d, got %d", MaxPIDs, len(a.PIDs))
	}
	for _, p := range a.PIDs {
		if !validPID(p) {
			return fmt.Errorf("pids: invalid pid %d", p)
		}
	}
	return nil
}

// ProcArgs are the args of proc.suspend, proc.resume and proc.terminate:
// {"pid":n,"created":"<RFC 3339 with nanoseconds>"}.
type ProcArgs = sysapi.ProcID

// ValidateProcID: a valid pid and a creation time.
func ValidateProcID(id sysapi.ProcID) error {
	if !validPID(id.PID) {
		return fmt.Errorf("invalid pid %d", id.PID)
	}
	if id.Created.IsZero() {
		return errors.New("no creation time")
	}
	return nil
}

func validPID(p int) bool { return p > 0 && int64(p) <= math.MaxUint32 }

// ReadFrame reads one frame body of at most MaxMessage bytes.
func ReadFrame(r io.Reader) ([]byte, error) { return ReadFrameMax(r, MaxMessage) }

// readChunk is how much ReadFrameMax reads (and allocates) at a time.
const readChunk = 32 << 10

// ReadFrameMax reads one frame body of at most max bytes. A clean end of
// stream before the header is io.EOF; a frame over max is ErrTooLarge (its
// body is not read). The body is allocated as it arrives, not up front from
// the announced length, so a peer that announces a large frame and sends
// nothing costs nothing.
func ReadFrameMax(r io.Reader, max int) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int64(binary.LittleEndian.Uint32(hdr[:]))
	if n > int64(max) {
		return nil, ErrTooLarge
	}
	b := make([]byte, 0, min(n, readChunk))
	for int64(len(b)) < n {
		k := min(n-int64(len(b)), readChunk)
		if int64(cap(b)-len(b)) < k {
			b = append(b, make([]byte, k)...)[:len(b)]
		}
		m, err := io.ReadFull(r, b[len(b):int64(len(b))+k])
		b = b[:len(b)+m]
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	return b, nil
}

// WriteFrame writes b as one frame, in a single Write.
func WriteFrame(w io.Writer, b []byte) error {
	if len(b) > MaxMessage {
		return ErrTooLarge
	}
	buf := make([]byte, 4+len(b))
	binary.LittleEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err := w.Write(buf)
	return err
}

// WriteMessage marshals v as JSON and writes it as one frame.
func WriteMessage(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, b)
}

// ReadMessage reads one frame and unmarshals it into v.
func ReadMessage(r io.Reader, v any) error {
	b, err := ReadFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// DecodeArgs decodes args strictly into v: unknown fields and trailing data
// are errors. Empty args decode as {}.
func DecodeArgs(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return errors.New("trailing data after args")
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data after args")
	}
	return nil
}
