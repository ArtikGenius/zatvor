package ipcountry

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

func cidr(t *testing.T, s string) *geodata.CIDR {
	t.Helper()
	p := netip.MustParsePrefix(s)
	return &geodata.CIDR{Ip: p.Addr().AsSlice(), Prefix: uint32(p.Bits())}
}

func writeGeoIP(t *testing.T) string {
	t.Helper()
	l := &geodata.GeoIPList{Entry: []*geodata.GeoIP{
		{Code: "NL", Cidr: []*geodata.CIDR{cidr(t, "185.12.40.0/24")}},
		{Code: "RU", Cidr: []*geodata.CIDR{cidr(t, "5.8.0.0/16")}},
		{Code: "PRIVATE", Cidr: []*geodata.CIDR{cidr(t, "10.0.0.0/8")}},
	}}
	b, err := proto.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "geoip.dat")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCountry(t *testing.T) {
	db, err := Load(writeGeoIP(t))
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{
		"185.12.40.17": "NL",
		"5.8.1.1":      "RU",
		"10.1.1.1":     "",
		"2001:db8::1":  "",
		"8.8.8.8":      "",
	} {
		if got := db.Country(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Country(%s) = %q, want %q", ip, got, want)
		}
	}
	if got := db.Country(netip.Addr{}); got != "" {
		t.Errorf("invalid addr = %q", got)
	}
}

func TestLoadMissing(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "none.dat")); err == nil {
		t.Fatal("want an error")
	}
}
