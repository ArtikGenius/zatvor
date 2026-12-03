package api

import (
	"bytes"
	"testing"
)

func TestTrafficEventWire(t *testing.T) {
	var b bytes.Buffer
	if err := writeEvent(&b, TrafficEvent(Traffic{Up: 1, Down: 2, UpTotal: 3, DownTotal: 4})); err != nil {
		t.Fatal(err)
	}
	want := "event: traffic\ndata: {\"up\":1,\"down\":2,\"upTotal\":3,\"downTotal\":4}\n\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
