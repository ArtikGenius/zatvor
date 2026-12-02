package xraystats

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
)

type fake struct {
	command.UnimplementedStatsServiceServer
	calls atomic.Int32
	stats []*command.Stat
	err   error
}

func (f *fake) QueryStats(context.Context, *command.QueryStatsRequest) (*command.QueryStatsResponse, error) {
	f.calls.Add(1)
	return &command.QueryStatsResponse{Stat: f.stats}, f.err
}

func serve(t *testing.T, f *fake) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	command.RegisterStatsServiceServer(s, f)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return l.Addr().String()
}

func TestTrafficSumsExactTags(t *testing.T) {
	f := &fake{stats: []*command.Stat{
		{Name: "outbound>>>vless-nl>>>traffic>>>uplink", Value: 10},
		{Name: "outbound>>>vless-nl>>>traffic>>>downlink", Value: 100},
		{Name: "outbound>>>vless-de>>>traffic>>>uplink", Value: 1},
		{Name: "outbound>>>vless-de>>>traffic>>>downlink", Value: 2},
		{Name: "outbound>>>proxy-dialer>>>traffic>>>downlink", Value: 9000},
		{Name: "outbound>>>vless-nl2>>>traffic>>>downlink", Value: 9001},
		{Name: "outbound>>>direct>>>traffic>>>downlink", Value: 5000},
		{Name: "inbound>>>vless-nl>>>traffic>>>downlink", Value: 7000},
	}}
	c := Client{Addr: serve(t, f), Tags: []string{"vless-nl", "vless-de"}}
	up, down, err := c.Traffic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if up != 11 || down != 102 {
		t.Fatalf("up %d down %d, want 11 and 102", up, down)
	}
}

func TestTrafficNoTags(t *testing.T) {
	f := &fake{}
	up, down, err := Client{Addr: serve(t, f)}.Traffic(context.Background())
	if err != nil || up != 0 || down != 0 || f.calls.Load() != 0 {
		t.Fatalf("up %d down %d err %v calls %d", up, down, err, f.calls.Load())
	}
}

func TestTrafficRefusesNonLoopback(t *testing.T) {
	for _, a := range []string{"192.0.2.1:1", "example.com:80", "nonsense"} {
		if _, _, err := (Client{Addr: a, Tags: []string{"x"}}).Traffic(context.Background()); err == nil {
			t.Errorf("%q: want an error", a)
		}
	}
}

func TestTrafficError(t *testing.T) {
	f := &fake{}
	addr := serve(t, f)
	f.err = context.DeadlineExceeded
	if _, _, err := (Client{Addr: addr, Tags: []string{"x"}}).Traffic(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
