package proto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{ID: 7, Op: OpHello, Args: json.RawMessage(`{"proto":1}`)}
	if err := WriteMessage(&buf, in); err != nil {
		t.Fatal(err)
	}
	if n := binary.LittleEndian.Uint32(buf.Bytes()[:4]); int(n) != buf.Len()-4 {
		t.Fatalf("length prefix %d, body %d", n, buf.Len()-4)
	}
	var out Request
	if err := ReadMessage(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.ID != 7 || out.Op != OpHello || string(out.Args) != `{"proto":1}` {
		t.Fatalf("got %+v", out)
	}
}

func TestReadFrameRejectsOversize(t *testing.T) {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], MaxMessage+1)
	_, err := ReadFrame(bytes.NewReader(hdr[:]))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	// Exactly the limit is allowed (reads the body).
	binary.LittleEndian.PutUint32(hdr[:], MaxMessage)
	body := append(hdr[:], make([]byte, MaxMessage)...)
	if b, err := ReadFrame(bytes.NewReader(body)); err != nil || len(b) != MaxMessage {
		t.Fatalf("limit frame: len %d err %v", len(b), err)
	}
	if err := WriteFrame(io.Discard, make([]byte, MaxMessage+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("WriteFrame oversize err = %v", err)
	}
}

func TestReadFrameTruncated(t *testing.T) {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 10)
	_, err := ReadFrame(bytes.NewReader(append(hdr[:], 1, 2, 3)))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader(nil)); err != io.EOF {
		t.Fatalf("empty stream err = %v, want io.EOF", err)
	}
}

func TestDecodeArgsStrict(t *testing.T) {
	var a HelloArgs
	if err := DecodeArgs(json.RawMessage(`{"proto":1,"extra":2}`), &a); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := DecodeArgs(json.RawMessage(`{"proto":1} {}`), &a); err == nil {
		t.Fatal("trailing data accepted")
	}
	var e HelloArgs
	if err := DecodeArgs(nil, &e); err != nil || e.Proto != 0 {
		t.Fatalf("empty args: %v %+v", err, e)
	}
	if err := DecodeArgs(json.RawMessage(`{"proto":1}`), &a); err != nil || a.Proto != 1 {
		t.Fatalf("got %v %+v", err, a)
	}
}

func TestValidateArgs(t *testing.T) {
	if err := (ConnsResetArgs{PIDs: []int{4, 8}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]int{nil, {0}, {-1}, {1 << 33}, make([]int, MaxPIDs+1)} {
		if err := (ConnsResetArgs{PIDs: bad}).Validate(); err == nil {
			t.Errorf("pids %v accepted", len(bad))
		}
	}
	now := time.Now()
	if err := ValidateProcID(sysapi.ProcID{PID: 12, Created: now}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []sysapi.ProcID{{PID: 0, Created: now}, {PID: 12}, {PID: 1 << 33, Created: now}} {
		if err := ValidateProcID(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestProcIDRoundTripKeepsNanoseconds(t *testing.T) {
	id := sysapi.ProcID{PID: 5, Created: time.Unix(1765000000, 123456700)}
	b, _ := json.Marshal(id)
	var out sysapi.ProcID
	if err := DecodeArgs(b, &out); err != nil || !out.Created.Equal(id.Created) {
		t.Fatalf("%s -> %+v %v", b, out, err)
	}
}

func TestReadFrameMaxLimit(t *testing.T) {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], MaxFirstMessage+1)
	if _, err := ReadFrameMax(bytes.NewReader(hdr[:]), MaxFirstMessage); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	binary.LittleEndian.PutUint32(hdr[:], 3)
	if b, err := ReadFrameMax(bytes.NewReader(append(hdr[:], 'a', 'b', 'c')), MaxFirstMessage); err != nil || string(b) != "abc" {
		t.Fatalf("small frame: %q %v", b, err)
	}
	if MaxFirstMessage > 4096 {
		t.Fatalf("MaxFirstMessage %d: hello is tiny", MaxFirstMessage)
	}
}

// A header that announces 1 MiB and then sends nothing must not make the
// reader allocate the announced size.
func TestReadFrameAllocatesIncrementally(t *testing.T) {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], MaxMessage)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < 16; i++ {
		if _, err := ReadFrame(bytes.NewReader(append(hdr[:], 1, 2, 3))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v", err)
		}
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
		t.Fatalf("16 truncated 1 MiB frames allocated %d bytes", got)
	}
}
