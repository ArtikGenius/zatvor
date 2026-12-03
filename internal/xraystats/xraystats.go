// Package xraystats reads Xray's traffic counters through its loopback
// stats API (StatsService, gRPC).
package xraystats

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// timeout bounds one Traffic call.
const timeout = 2 * time.Second

// Client talks to the api inbound of one Xray run.
type Client struct {
	Addr string // host:port, loopback only
	// Tags are the exact tags of the outbounds that carry tunnel traffic
	// (gen.Report.ProxyOutbounds). With none, Traffic reads nothing.
	Tags []string
}

// Traffic returns the bytes sent (up) and received (down) since Xray started
// through the outbounds named in Tags
// (outbound>>>TAG>>>traffic>>>uplink|downlink, exact tag match).
func (c Client) Traffic(ctx context.Context) (up, down int64, err error) {
	if len(c.Tags) == 0 {
		return 0, 0, nil
	}
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return 0, 0, errors.New("xraystats: bad address")
	}
	if a, perr := netip.ParseAddr(host); perr != nil || !a.IsLoopback() {
		return 0, 0, errors.New("xraystats: the stats address must be a loopback IP")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := grpc.NewClient(c.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return 0, 0, fmt.Errorf("xraystats: %w", err)
	}
	defer conn.Close()
	resp, err := command.NewStatsServiceClient(conn).QueryStats(ctx, &command.QueryStatsRequest{Pattern: "outbound>>>"})
	if err != nil {
		return 0, 0, fmt.Errorf("xraystats: query: %w", err)
	}
	for _, s := range resp.GetStat() {
		parts := strings.Split(s.GetName(), ">>>")
		if len(parts) != 4 || parts[0] != "outbound" || !slices.Contains(c.Tags, parts[1]) || parts[2] != "traffic" {
			continue
		}
		switch parts[3] {
		case "uplink":
			up += s.GetValue()
		case "downlink":
			down += s.GetValue()
		}
	}
	return up, down, nil
}
