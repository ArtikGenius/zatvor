package api

import (
	"bytes"
	"testing"

	"github.com/ArtikGenius/zatvor/internal/history"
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

func TestNotifyEventWire(t *testing.T) {
	var b bytes.Buffer
	n := history.Notice{Kind: history.NoticeBlink, Quiet: true, Text: map[string]string{"ru": "VPN моргнул на 8 с", "en": "VPN blinked for 8 s"}}
	if err := writeEvent(&b, NotifyEvent(n)); err != nil {
		t.Fatal(err)
	}
	want := "event: notify\ndata: {\"kind\":\"blink\",\"quiet\":true,\"text\":{\"en\":\"VPN blinked for 8 s\",\"ru\":\"VPN моргнул на 8 с\"}}\n\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
